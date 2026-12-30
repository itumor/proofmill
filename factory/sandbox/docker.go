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

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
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
// It ends what the command left in the background: that would hold kubectl exec until the time is over,
// and could still change the files. Only the user of the sandbox does this, never one of this machine.
const script = `tar -xf - -C /work && cd /work/src || exit 125
"$@" </dev/null >&2
rc=$?
[ "$(id -u)" != 65532 ] || kill -9 -1 2>/dev/null
[ -z "$RETURN" ] || tar -cf - -C /work/src . || exit 125
[ -z "$TRANSCRIPT" ] || tar -cf - -C /work ` + transcriptName + ` 2>/dev/null
exit $rc`

// transcriptName is where a harness leaves its transcript, in /work. It comes back as a second archive
// behind the files, so that no file of the repo can take its place.
const transcriptName = "proofmill-transcript.jsonl"

func (d Docker) Run(ctx context.Context, r ports.Run) (out ports.Outcome, err error) {
	started := false
	defer func() {
		if err != nil && !started {
			err = fmt.Errorf("%w: %w", ports.ErrNotStarted, err)
		}
	}()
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
		var end func() spending
		host, end, err = d.open(ctx, name, labels, way, r, stop)
		defer func() {
			s := end()
			out.Usage, err = s.usage, s.explain(out, err)
		}()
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
	args := append([]string{"--rm", "-i", "--pull", "never", "--log-driver", "none", "--name", name}, labels...)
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
		"--env", "RETURN="+ret, "--env", "TRANSCRIPT="+wanted(ctx, r),
		"--entrypoint", "sh", r.Image, "-c", script, "sh")
	defer remove(name)
	if err := create(ctx, "create", append(args, r.Command...)...); err != nil {
		return out, err
	}
	started = true
	cmd := apart(exec.CommandContext(ctx, "docker", "start", "-a", "-i", name))
	cmd.Cancel = func() error {
		remove(name) // killing only the client would leave the container running
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 5 * time.Second

	return exchange(ctx, cancel, cmd, r)
}

// open makes the network of one run and starts the proxy in it. The key goes to the proxy through
// its standard input, so that no variable, argument or file of a container holds it.
func (d Docker) open(ctx context.Context, name string, labels []string, way *proxy.Config, r ports.Run, stop func(error)) (host string, end func() spending, err error) {
	side := name + "-proxy"
	var p *session
	end = func() spending {
		remove(name) // the worker first, so that no new call starts
		u := p.end(func() { remove(side) })
		remove(side)
		clean(name)
		return u
	}
	// "isolated" takes the address of this machine out of the network. Older versions of Docker
	// refuse the option, and then nothing runs.
	args := append([]string{"create", "--internal", "--opt", "com.docker.network.bridge.gateway_mode_ipv4=isolated"}, labels...)
	if err = create(ctx, "network", append(args, name)...); err != nil {
		return "", end, err
	}
	subnet, err := docker(ctx, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", name)
	if err != nil {
		return "", end, err
	}
	if way.Listen, err = netip.ParsePrefix(subnet); err != nil {
		return "", end, err
	}
	args = append([]string{"--rm", "-i", "--pull", "never", "--log-driver", "none", "--name", side, "--network", d.set.Network,
		"--read-only", "--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "256", "--memory", "512m", "--memory-swap", "512m"}, labels...)
	if err = create(ctx, "create", append(args, append([]string{d.set.ProxyImage}, proxyCommand...)...)...); err != nil {
		return "", end, err
	}
	if _, err = docker(ctx, "network", "connect", name, side); err != nil {
		return "", end, err
	}
	// Not bound to ctx: at a timeout the proxy still has to report what the job used.
	if p, err = d.start(ctx, apart(exec.Command("docker", "start", "-a", "-i", side)), way, r, stop); err != nil {
		return "", end, err
	}
	host, err = docker(ctx, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+name+"\").IPAddress}}", side)
	return host, end, err
}

// proxyCommand runs the proxy in the image of the factory.
var proxyCommand = []string{"--config", "/etc/proofmill/proxy.yaml", "proxy"}

// docker returns the output of a short command. No argument holds a secret.
func docker(ctx context.Context, args ...string) (string, error) {
	var out, problem bytes.Buffer
	cmd := apart(exec.CommandContext(ctx, "docker", args...))
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(problem.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// create makes a container or a network. The end of a job does not interrupt it: Docker would make
// the thing all the same, after remove looked for it.
func create(ctx context.Context, verb string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slow, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, err := docker(slow, append([]string{verb}, args...)...)
	return err
}

func clean(network string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	docker(ctx, "network", "rm", network)
}

// Clean removes what a killed router left behind.
func (d Docker) Clean() error { return d.claim(reap) }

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
	files := map[string][]byte{"job/plan.json": plan, "job/ticket.json": ticket, "job/feedback.txt": []byte(r.Feedback), "job/guide.md": []byte(r.Guide), "job/repo.txt": []byte(r.Repo + "\n")}
	if r.Findings != "" {
		files["job/findings.json"] = []byte(r.Findings)
	}
	for name, b := range files {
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
	apart(exec.CommandContext(ctx, "docker", "rm", "-f", name)).Run()
}

// readyLimit is how long the questions of Ready may take together. They take a second on a machine that is not busy.
var readyLimit = 2 * time.Minute

// Ready reports in one sentence why the sandbox cannot start, or nil.
func (d Docker) Ready(ctx context.Context, image string) error {
	ctx, cancel := context.WithTimeout(ctx, readyLimit) // a Docker that hangs would hold the job for ever
	defer cancel()
	version, err := docker(ctx, "version", "-f", "{{.Server.Version}}")
	if err != nil {
		return errors.New("Docker does not answer, so no sandbox can start. In a container, look at PROOFMILL_DOCKER_GID.")
	}
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", image).Run(); ctx.Err() != nil {
		return fmt.Errorf("Docker does not answer: %w", ctx.Err())
	} else if err != nil {
		return ports.Final(fmt.Errorf("Image %s is not on this machine; pull it first, because the router never pulls.", image))
	}
	if d.core != nil && d.set.Runtime == "gvisor" {
		if list, err := docker(ctx, "info", "-f", "{{json .Runtimes}}"); err != nil || !strings.Contains(list, `"runsc"`) {
			return ports.Final(errors.New("Docker has no runtime runsc, so no sandbox with gVisor can start."))
		}
	}
	if d.needsProxy() {
		if n, err := strconv.Atoi(strings.Split(version, ".")[0]); err == nil && n < 28 {
			return ports.Final(fmt.Errorf("Docker is version %s, and a sandbox with a network needs 28 or later.", version))
		}
		if _, err := docker(ctx, "network", "inspect", d.set.Network); err != nil {
			return ports.Final(fmt.Errorf("Docker has no network %s, so the proxy of a sandbox has no way out: look at sandbox.network.", d.set.Network))
		}
		if _, err := docker(ctx, "image", "inspect", d.set.ProxyImage); err != nil {
			return ports.Final(fmt.Errorf("Image %s with the proxy is not on this machine; build it with make -C deploy image, or set sandbox.proxy_image.", d.set.ProxyImage))
		}
	}
	return nil
}
