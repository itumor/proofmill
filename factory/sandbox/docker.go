// Package sandbox runs untrusted work in a disposable container.
package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/provider"
	"github.com/sortie-ai/sortie/factory/proxy"
)

func init() {
	ports.Register("sandbox", "docker", func(e ports.Env) (ports.Sandbox, error) {
		c, err := newCore(e)
		return Docker{c}, err
	})
}

// Docker needs only the docker command. No folder, socket, variable or network of this machine
// reaches the container. Without an allow list and without a model there is no network at all.
// Otherwise the worker sits alone in a network without a way out, next to a proxy container.
type Docker struct{ *core }

// script unpacks stdin, runs the command with its output on stderr, and returns the files on stdout.
const script = `tar -xf - -C /work && cd /work/src || exit 125
"$@" </dev/null >&2
rc=$?
[ -z "$RETURN" ] || tar -cf - -C /work/src . || exit 125
exit $rc`

func (d Docker) Run(ctx context.Context, r ports.Run) (out ports.Outcome, err error) {
	if err := d.claim(reap); err != nil {
		return out, err
	}
	way, err := d.way(r)
	if err != nil {
		return out, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.Limits.TimeoutS)*time.Second)
	defer cancel()
	name := "proofmill-run-" + randomID()
	labels := []string{"--label", "proofmill.sandbox=1"}
	if d.core != nil {
		labels = append(labels, "--label", "proofmill.owner="+d.owner)
	}
	network, host := "none", ""
	if way != nil {
		network = name
		var end func() contract.Usage
		host, end, err = d.open(ctx, name, labels, way, r, stop)
		defer func() { out.Usage = end() }()
		if err != nil {
			return out, err
		}
	}
	mem := strconv.Itoa(r.Limits.MemoryMB)
	tmpfs := "rw,exec,nosuid,nodev,uid=65532,gid=65532,mode=0700,size=" + strconv.Itoa(r.Limits.MemoryMB/2) + "m"
	ret := ""
	if r.Result != "" {
		ret = "1"
	}
	args := append([]string{"run", "--rm", "-i", "--pull", "never", "--name", name}, labels...)
	for k, v := range variables(way, host) {
		args = append(args, "--env", k+"="+v)
	}
	if d.core != nil && d.set.Runtime == "gvisor" {
		args = append(args, "--runtime", "runsc")
	}
	args = append(args,
		"--network", network, "--read-only", "--tmpfs", "/work:"+tmpfs, "--tmpfs", "/tmp:"+tmpfs,
		"--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", mem+"m", "--memory-swap", mem+"m",
		"--cpus", strconv.FormatFloat(r.Limits.CPU, 'f', -1, 64),
		"--env", "RETURN="+ret,
		"--entrypoint", "sh", r.Image, "-c", script, "sh")
	cmd := exec.CommandContext(ctx, "docker", append(args, r.Command...)...)
	cmd.Cancel = func() error {
		remove(name) // killing only the client would leave the container running
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 5 * time.Second
	defer remove(name)

	log := &provider.Tail{Max: 64 << 10}
	cmd.Stderr = log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return ports.Outcome{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ports.Outcome{}, err
	}
	if err := cmd.Start(); err != nil {
		return ports.Outcome{}, err
	}
	sent := make(chan error, 1)
	go func() {
		defer stdin.Close()
		sent <- feed(stdin, r)
	}()
	var unpackErr error
	if r.Result != "" {
		unpackErr = unpack(stdout, r.Result)
	}
	if unpackErr != nil {
		cancel()
	}
	io.Copy(io.Discard, stdout)
	err = cmd.Wait()
	sendErr := <-sent

	out.Log = log.String()
	var exit *exec.ExitError
	switch {
	case cause(ctx) != nil:
		return out, fmt.Errorf("stopped: %w", cause(ctx))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out, fmt.Errorf("stopped after %d seconds", r.Limits.TimeoutS)
	case errors.As(err, &exit):
		out.ExitCode = exit.ExitCode()
	case err != nil && unpackErr == nil:
		return out, err
	}
	if out.ExitCode == 125 {
		return out, fmt.Errorf("sandbox did not start: %s", out.Log)
	}
	if unpackErr != nil {
		return out, unpackErr
	}
	return out, sendErr
}

// open makes the network of one run and starts the proxy in it. The key goes to the proxy through
// its standard input, so that no variable, argument or file of a container holds it.
func (d Docker) open(ctx context.Context, name string, labels []string, way *proxy.Config, r ports.Run, stop func(error)) (host string, end func() contract.Usage, err error) {
	side := name + "-proxy"
	var stdin io.WriteCloser
	var cmd *exec.Cmd
	used := make(chan contract.Usage, 1)
	end = func() (u contract.Usage) {
		remove(name) // the worker first, so that no new call starts
		if cmd != nil {
			stdin.Close() // the proxy finishes open calls, reports them and ends
			select {
			case u = <-used:
			case <-time.After(20 * time.Second):
				remove(side)
				u = <-used
			}
			cmd.Wait()
		}
		remove(side)
		clean(name)
		return u
	}
	// "isolated" takes the address of this machine out of the network. Older versions of Docker
	// refuse the option, and then nothing runs.
	args := append([]string{"network", "create", "--internal", "--opt", "com.docker.network.bridge.gateway_mode_ipv4=isolated"}, labels...)
	if _, err = docker(ctx, append(args, name)...); err != nil {
		return "", end, err
	}
	subnet, err := docker(ctx, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", name)
	if err != nil {
		return "", end, err
	}
	if way.Listen, err = netip.ParsePrefix(subnet); err != nil {
		return "", end, err
	}
	args = append([]string{"create", "--rm", "-i", "--pull", "never", "--name", side, "--network", d.set.Network,
		"--read-only", "--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "256", "--memory", "256m", "--memory-swap", "256m"}, labels...)
	if _, err = docker(ctx, append(args, append([]string{d.set.ProxyImage}, proxyCommand...)...)...); err != nil {
		return "", end, err
	}
	if _, err = docker(ctx, "network", "connect", name, side); err != nil {
		return "", end, err
	}
	config, err := json.Marshal(way)
	if err != nil {
		return "", end, err
	}
	// Not bound to ctx: at a timeout the proxy still has to report what the job used.
	c := exec.Command("docker", "start", "-a", "-i", side)
	if stdin, err = c.StdinPipe(); err != nil {
		return "", end, err
	}
	events, err := c.StdoutPipe()
	if err != nil {
		return "", end, err
	}
	problem := &provider.Tail{Max: 4 << 10}
	c.Stderr = problem
	if err = c.Start(); err != nil {
		return "", end, err
	}
	cmd = c
	ready := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		u := d.watch(r.Ticket.Key, events, ready, stop)
		close(ended)
		used <- u
	}()
	if _, err = stdin.Write(append(config, '\n')); err != nil {
		return "", end, errors.New("the proxy did not start")
	}
	select {
	case <-ready:
	case <-ended:
		return "", end, fmt.Errorf("the proxy did not start: %s", problem)
	case <-ctx.Done():
		return "", end, errors.New("the proxy did not start in time")
	}
	host, err = docker(ctx, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+name+"\").IPAddress}}", side)
	return host, end, err
}

// proxyCommand runs the proxy in the image of the factory.
var proxyCommand = []string{"--config", "/etc/proofmill/proxy.yaml", "proxy"}

// docker returns the output of a short command. No argument holds a secret.
func docker(ctx context.Context, args ...string) (string, error) {
	var out, problem bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(problem.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func clean(network string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	docker(ctx, "network", "rm", network)
}

// reap removes the sandboxes that a killed router left behind.
func reap(owner string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, kind := range []struct{ list, remove []string }{
		{[]string{"ps", "-aq"}, []string{"rm", "-f"}},
		{[]string{"network", "ls", "-q"}, []string{"network", "rm"}},
	} {
		ids, err := docker(ctx, append(kind.list, "--filter", "label=proofmill.owner="+owner)...)
		if err != nil {
			return err
		}
		for _, id := range strings.Fields(ids) {
			docker(ctx, append(kind.remove, id)...) // --rm may be faster
		}
	}
	return nil
}

func feed(w io.Writer, r ports.Run) error {
	tw := tar.NewWriter(w)
	if err := pack(tw, r.Source, "src"); err != nil {
		return err
	}
	plan, err := json.MarshalIndent(r.Plan, "", "  ")
	if err != nil {
		return err
	}
	ticket, err := json.MarshalIndent(r.Ticket, "", "  ")
	if err != nil {
		return err
	}
	for name, b := range map[string][]byte{"job/plan.json": plan, "job/ticket.json": ticket, "job/feedback.txt": []byte(r.Feedback)} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b))}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, bytes.NewReader(b)); err != nil {
			return err
		}
	}
	return tw.Close()
}

func remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
}

// Ready reports in one sentence why the sandbox cannot start, or nil.
func (d Docker) Ready(ctx context.Context, image string) error {
	if err := exec.CommandContext(ctx, "docker", "version").Run(); err != nil {
		return errors.New("Docker does not answer, so no sandbox can start.")
	}
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", image).Run(); err != nil {
		return fmt.Errorf("Image %s is not on this machine; pull it first, because the router never pulls.", image)
	}
	if d.needsProxy() {
		if _, err := docker(ctx, "image", "inspect", d.set.ProxyImage); err != nil {
			return fmt.Errorf("Image %s with the proxy is not on this machine; build it with make -C deploy image, or set sandbox.proxy_image.", d.set.ProxyImage)
		}
	}
	return nil
}
