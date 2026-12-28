// Package sandbox runs untrusted work in a disposable container.
package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"

	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/provider"
)

func init() {
	ports.Register("sandbox", "docker", func(ports.Env) (ports.Sandbox, error) { return Docker{}, nil })
}

// Docker needs only the docker command. No folder, socket, variable or network of this machine
// reaches the container.
// ponytail: no network at all. The model proxy and the outbound proxy come with the Run workstream.
type Docker struct{}

// script unpacks stdin, runs the command with its output on stderr, and returns the files on stdout.
const script = `tar -xf - -C /work && cd /work/src || exit 125
"$@" </dev/null >&2
rc=$?
[ -z "$RETURN" ] || tar -cf - -C /work/src . || exit 125
exit $rc`

func (Docker) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.Limits.TimeoutS)*time.Second)
	defer cancel()
	id := make([]byte, 8)
	rand.Read(id)
	name := "proofmill-run-" + hex.EncodeToString(id)
	mem := strconv.Itoa(r.Limits.MemoryMB)
	tmpfs := "rw,exec,nosuid,nodev,uid=65532,gid=65532,mode=0700,size=" + strconv.Itoa(r.Limits.MemoryMB/2) + "m"
	ret := ""
	if r.Result != "" {
		ret = "1"
	}
	args := []string{"run", "--rm", "-i", "--pull", "never", "--name", name,
		"--label", "proofmill.sandbox=1",
		"--network", "none", "--read-only", "--tmpfs", "/work:" + tmpfs, "--tmpfs", "/tmp:" + tmpfs,
		"--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", mem + "m", "--memory-swap", mem + "m",
		"--cpus", strconv.FormatFloat(r.Limits.CPU, 'f', -1, 64),
		"--env", "HOME=/tmp", "--env", "RETURN=" + ret,
		"--entrypoint", "sh", r.Image, "-c", script, "sh"}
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

	out := ports.Outcome{Log: log.String()}
	var exit *exec.ExitError
	switch {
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
	for name, b := range map[string][]byte{"job/plan.json": plan, "job/ticket.json": ticket, "job/feedback.txt": []byte(r.Feedback), "job/guide.md": []byte(r.Guide), "job/repo.txt": []byte(r.Repo + "\n")} {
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
func (Docker) Ready(ctx context.Context, image string) error {
	if err := exec.CommandContext(ctx, "docker", "version").Run(); err != nil {
		return errors.New("Docker does not answer, so no sandbox can start.")
	}
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", image).Run(); err != nil {
		return fmt.Errorf("Image %s is not on this machine; pull it first, because the router never pulls.", image)
	}
	return nil
}
