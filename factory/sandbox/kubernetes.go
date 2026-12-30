package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
)

func init() {
	ports.Register("sandbox", "kubernetes", func(e ports.Env) (ports.Sandbox, error) {
		c, err := newCore(e)
		return Kubernetes{c}, err
	})
}

// Kubernetes needs only the kubectl command. Each run is a pod without a service account, a volume
// of the node or a name server. A network policy leaves it one way out, its own proxy pod. The
// worker starts only after a first container has seen that the policy works, because a cluster
// without a policy engine accepts policies and ignores them.
type Kubernetes struct{ *core }

type object = map[string]any

func (k Kubernetes) command(ctx context.Context, args ...string) *exec.Cmd {
	flags := []string{"--namespace", k.set.Namespace}
	if k.set.Kubeconfig != "" {
		flags = append(flags, "--kubeconfig", k.set.Kubeconfig)
	}
	if k.set.Context != "" {
		flags = append(flags, "--context", k.set.Context)
	}
	return apart(exec.CommandContext(ctx, "kubectl", append(flags, args...)...))
}

func (k Kubernetes) kubectl(ctx context.Context, stdin []byte, args ...string) (string, error) {
	var out, problem bytes.Buffer
	cmd := k.command(ctx, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &problem
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, strings.TrimSpace(problem.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (k Kubernetes) Run(ctx context.Context, r ports.Run) (out ports.Outcome, err error) {
	started := false
	defer func() {
		if err != nil && !started {
			err = fmt.Errorf("%w: %w", ports.ErrNotStarted, err)
		}
	}()
	if err := k.claim(k.reap); err != nil {
		return out, err
	}
	way, err := k.way(r)
	if err != nil {
		return out, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.Limits.TimeoutS)*time.Second)
	defer cancel()
	name := "proofmill-run-" + randomID()
	var p *session
	defer func() {
		k.remove("pod", name) // the worker first, so that no new call starts
		s := p.end(func() { k.remove("pod", name+"-proxy") })
		out.Usage, err = s.usage, s.explain(out, err)
		k.remove("pod", name+"-proxy")
		k.remove("networkpolicy", name)
		k.remove("networkpolicy", name+"-proxy")
	}()

	if err := k.alone(ctx); err != nil {
		return out, err
	}
	objects := []any{k.policy(name, way)}
	if way != nil {
		objects = append(objects, k.proxyPolicy(name), k.pod(name+"-proxy", "proxy", r.Limits.TimeoutS, object{
			"name": "main", "image": k.set.ProxyImage, "command": sleep(r.Limits.TimeoutS), "resources": resources(1, 512), "securityContext": locked(),
		}, nil))
	}
	if err := k.create(ctx, objects...); err != nil {
		return out, err
	}
	host := ""
	if way != nil {
		if host, err = k.ready(ctx, name+"-proxy"); err != nil {
			return out, err
		}
		args := append([]string{"exec", "-i", name + "-proxy", "-c", "main", "--", "proofmill"}, proxyCommand...)
		if p, err = k.start(ctx, k.command(context.Background(), args...), way, r, stop); err != nil {
			return out, err
		}
	}
	if err := k.create(ctx, k.worker(name, way, host, r, wanted(ctx, r))); err != nil {
		return out, err
	}
	if _, err := k.ready(ctx, name); err != nil {
		return out, err
	}
	cmd := k.command(ctx, append([]string{"exec", "-i", name, "-c", "main", "--", "sh", "-c", script, "sh"}, r.Command...)...)
	cmd.WaitDelay = 5 * time.Second
	started = true
	out, err = exchange(ctx, cancel, cmd, r)
	if err == nil && out.ExitCode != 0 && !strings.Contains(out.Log, "command terminated with exit code") {
		return out, fmt.Errorf("the connection to the sandbox broke: %s", out.Log)
	}
	return out, err
}

func sleep(seconds int) []string { return []string{"sleep", strconv.Itoa(seconds + 60)} }

func resources(cpu float64, memory int) object {
	m := object{"cpu": strconv.FormatFloat(cpu, 'f', -1, 64), "memory": strconv.Itoa(memory) + "Mi"}
	return object{"limits": m, "requests": object{"cpu": "100m", "memory": m["memory"]}}
}

func locked() object {
	return object{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": object{"drop": []string{"ALL"}}}
}

func (k Kubernetes) labels(name, role string) object {
	return object{"proofmill.sandbox": "1", "proofmill.owner": k.owner, "proofmill.run": name, "proofmill.role": role}
}

func (k Kubernetes) pod(name, role string, timeout int, main object, first []any) object {
	run := strings.TrimSuffix(name, "-proxy")
	spec := object{
		"restartPolicy": "Never", "automountServiceAccountToken": false, "enableServiceLinks": false,
		"activeDeadlineSeconds": timeout + 120, "terminationGracePeriodSeconds": 0,
		"securityContext": object{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532, "seccompProfile": object{"type": "RuntimeDefault"}},
		"containers":      []any{main},
	}
	if first != nil {
		spec["initContainers"] = first
	}
	if k.set.PullSecret != "" {
		spec["imagePullSecrets"] = []any{object{"name": k.set.PullSecret}}
	}
	return object{"apiVersion": "v1", "kind": "Pod", "metadata": object{"name": name, "labels": k.labels(run, role)}, "spec": spec}
}

func (k Kubernetes) worker(name string, way *proxy.Config, host string, r ports.Run, transcript string) object {
	ret := ""
	if r.Result != "" {
		ret = "1"
	}
	env := []any{object{"name": "RETURN", "value": ret}, object{"name": "TRANSCRIPT", "value": transcript}}
	for key, v := range variables(way, host) {
		env = append(env, object{"name": key, "value": v})
	}
	main := object{"name": "main", "image": r.Image, "command": sleep(r.Limits.TimeoutS), "env": env, "securityContext": locked(),
		"resources":    resources(r.Limits.CPU, r.Limits.MemoryMB),
		"volumeMounts": []any{object{"name": "work", "mountPath": "/work"}, object{"name": "tmp", "mountPath": "/tmp"}}}
	guard := object{"name": "guard", "image": k.set.ProxyImage, "args": append(append([]string{}, proxyCommand...), "guard"),
		"securityContext": locked(), "resources": resources(1, 128)}
	pod := k.pod(name, "worker", r.Limits.TimeoutS, main, []any{guard})
	spec := pod["spec"].(object)
	size := strconv.Itoa(r.Limits.MemoryMB/2) + "Mi"
	spec["volumes"] = []any{object{"name": "work", "emptyDir": object{"medium": "Memory", "sizeLimit": size}},
		object{"name": "tmp", "emptyDir": object{"medium": "Memory", "sizeLimit": size}}}
	spec["dnsPolicy"], spec["dnsConfig"] = "None", object{"nameservers": []string{"127.0.0.1"}} // nobody listens there
	if k.set.Runtime == "gvisor" {
		spec["runtimeClassName"] = "gvisor"
	}
	return pod
}

func (k Kubernetes) selector(run, role string) object {
	return object{"matchLabels": object{"proofmill.run": run, "proofmill.role": role}}
}

func (k Kubernetes) netpol(name, run, role string, spec object) object {
	spec["podSelector"], spec["policyTypes"] = k.selector(run, role), []string{"Ingress", "Egress"}
	return object{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": object{"name": name, "labels": k.labels(run, role)}, "spec": spec}
}

func proxyPorts() []any {
	return []any{object{"protocol": "TCP", "port": 8080}, object{"protocol": "TCP", "port": 8081}}
}

// policy closes the worker in both directions, except for the ports of its proxy.
func (k Kubernetes) policy(name string, way *proxy.Config) object {
	egress := []any{}
	if way != nil {
		egress = append(egress, object{"to": []any{object{"podSelector": k.selector(name, "proxy")}}, "ports": proxyPorts()})
	}
	return k.netpol(name, name, "worker", object{"ingress": []any{}, "egress": egress})
}

// proxyPolicy lets only the worker of the same run use the proxy.
func (k Kubernetes) proxyPolicy(name string) object {
	return k.netpol(name+"-proxy", name, "proxy", object{"egress": []any{object{}},
		"ingress": []any{object{"from": []any{object{"podSelector": k.selector(name, "worker")}}, "ports": proxyPorts()}}})
}

func (k Kubernetes) create(ctx context.Context, objects ...any) error {
	b, err := json.Marshal(object{"apiVersion": "v1", "kind": "List", "items": objects})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The end of a job does not interrupt this: the cluster would make the pod all the same, after
	// remove looked for it.
	slow, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, err = k.kubectl(slow, b, "create", "-f", "-")
	return err
}

// alone refuses a namespace in which another network policy opens a way out for the workers: policies add
// up, so the one of the sandbox could not close it again. A selector with expressions counts as a match.
func (k Kubernetes) alone(ctx context.Context) error {
	text, err := k.kubectl(ctx, nil, "get", "networkpolicy", "-l", "!proofmill.sandbox", "-o", "json")
	if err != nil {
		return err
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct {
				PodSelector struct{ MatchLabels map[string]string }
				Egress      []any
			}
		}
	}
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		return err
	}
	worker := k.labels("", "worker")
next:
	for _, p := range list.Items {
		if len(p.Spec.Egress) == 0 {
			continue
		}
		for key, v := range p.Spec.PodSelector.MatchLabels {
			if worker[key] != v {
				continue next
			}
		}
		return fmt.Errorf("the network policy %s in the namespace %s also opens a way out for the workers: give the factory a namespace of its own", p.Metadata.Name, k.set.Namespace)
	}
	return nil
}

// ready waits for the main container and returns the address of the pod.
func (k Kubernetes) ready(ctx context.Context, name string) (string, error) {
	why := ": the cluster did not answer"
	for {
		text, err := k.kubectl(ctx, nil, "get", "pod", name, "-o", "json")
		if err != nil && ctx.Err() != nil { // also when the time runs out during kubectl: the last answer holds the reason
			return "", fmt.Errorf("pod %s did not start in time%s", name, why)
		}
		if err != nil {
			return "", err
		}
		var p struct {
			Status struct {
				Phase, PodIP, Message                    string
				Conditions                               []struct{ Type, Status, Message string }
				InitContainerStatuses, ContainerStatuses []status
			}
		}
		if err := json.Unmarshal([]byte(text), &p); err != nil {
			return "", err
		}
		s := p.Status
		if s.Phase == "Running" && len(s.ContainerStatuses) == 1 && s.ContainerStatuses[0].Ready {
			return s.PodIP, nil
		}
		for _, c := range append(s.InitContainerStatuses, s.ContainerStatuses...) {
			if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
				if c.Name == "guard" {
					return "", errors.New("the cluster does not enforce network policies, so no worker may start")
				}
				return "", fmt.Errorf("pod %s ended: %s %s", name, t.Reason, t.Message)
			}
			if w := c.State.Waiting; w != nil && (strings.HasPrefix(w.Reason, "ErrImage") || w.Reason == "ImagePullBackOff" || strings.HasPrefix(w.Reason, "Create")) {
				return "", fmt.Errorf("pod %s cannot start: %s %s", name, w.Reason, w.Message)
			}
		}
		if s.Phase == "Failed" || s.Phase == "Succeeded" {
			return "", fmt.Errorf("pod %s ended: %s", name, s.Message)
		}
		why = ""
		for _, c := range s.Conditions {
			if c.Type == "PodScheduled" && c.Status == "False" {
				why = ": " + c.Message
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
}

type status struct {
	Name  string
	Ready bool
	State struct {
		Waiting    *struct{ Reason, Message string }
		Terminated *struct {
			ExitCode        int
			Reason, Message string
		}
	}
}

func (k Kubernetes) remove(kind, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	k.kubectl(ctx, nil, "delete", kind, name, "--ignore-not-found", "--wait=false")
}

// Clean removes what a killed router left behind.
func (k Kubernetes) Clean() error { return k.claim(k.reap) }

func (k Kubernetes) reap(owner string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := k.kubectl(ctx, nil, "delete", "pod,networkpolicy", "-l", "proofmill.owner="+owner, "--wait=false")
	return err
}

// Ready reports in one sentence why the sandbox cannot start, or nil.
func (k Kubernetes) Ready(ctx context.Context, image string) error {
	ctx, cancel := context.WithTimeout(ctx, readyLimit)
	defer cancel()
	if _, err := k.kubectl(ctx, nil, "auth", "can-i", "create", "pods/exec"); err != nil {
		return errors.New("The cluster does not answer or does not let the factory start pods, so no sandbox can start.")
	}
	if k.set.Runtime == "gvisor" {
		if _, err := k.kubectl(ctx, nil, "get", "runtimeclass", "gvisor"); err != nil {
			return errors.New("The cluster has no runtime class gvisor.")
		}
	}
	if err := k.alone(ctx); err != nil {
		return fmt.Errorf("No sandbox can start: %w.", err)
	}
	return nil
}
