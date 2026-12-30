package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/waittest"
)

// fake puts a docker command first in the PATH that writes down its arguments and its process group.
// When broken is set, it answers nothing but an error, like a Docker that is stopped.
func fake(t *testing.T, broken bool) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	text := "#!/bin/sh\necho \"$(ps -o pgid= -p $$ | tr -d ' ') $*\" >> '" + dir + "/calls'\n"
	if broken {
		text += "echo 'Cannot connect to the Docker daemon' >&2; exit 1\n"
	} else {
		text += "case $1 in start) cat >/dev/null; exit 3;; esac\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(b) }
}

func job(t *testing.T) ports.Run {
	return ports.Run{Image: "worker", Source: t.TempDir(), Command: []string{"true"}, Limits: contract.Limits{CPU: 1, MemoryMB: 64, TimeoutS: 20}}
}

// Docker keeps the output of a container on the disk of its machine without any limit, unless it is
// told not to. The files of a job come back on the same way.
func TestDockerKeepsNoOutput(t *testing.T) {
	calls := fake(t, false)
	if _, err := (Docker{}).Run(t.Context(), job(t)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(), "--log-driver none") {
		t.Error("the output of the worker fills the disk:", calls())
	}
}

// Ctrl-C in a terminal goes to every process of the group. A docker command that dies of it cannot
// clean up any more.
func TestCtrlCDoesNotReachDocker(t *testing.T) {
	calls := fake(t, false)
	if _, err := (Docker{}).Run(t.Context(), job(t)); err != nil {
		t.Fatal(err)
	}
	ours := strconv.Itoa(syscall.Getpgrp())
	for _, line := range strings.Split(strings.TrimSpace(calls()), "\n") {
		if group, args, _ := strings.Cut(line, " "); group == ours {
			t.Error("in the process group of the router: docker", args)
		}
	}
}

// A stopped Docker is no failure of the worker, so it must not count as a try of the ticket.
func TestNotStarted(t *testing.T) {
	fake(t, false)
	if o, err := (Docker{}).Run(t.Context(), job(t)); err != nil || o.ExitCode != 3 || errors.Is(err, ports.ErrNotStarted) {
		t.Error("control: a worker that ran and failed:", o, err)
	}
	fake(t, true)
	_, err := (Docker{}).Run(t.Context(), job(t))
	if !errors.Is(err, ports.ErrNotStarted) || !strings.Contains(err.Error(), "Cannot connect") {
		t.Error(err)
	}
}

// Somebody tries a new release with a copy of the data folder. Its router must not remove the
// sandboxes that run for the original.
func TestACopiedFolderHasItsOwnOwner(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	none := func(string) error { return nil }
	a := &core{data: first}
	if err := a.claim(none); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(first, "sandbox.owner"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(second, "sandbox.owner"), b, 0o600)
	c := &core{data: second}
	if err := c.claim(func(owner string) error {
		if owner == a.owner {
			t.Error("the copy removes the sandboxes of the original")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c.owner == a.owner {
		t.Error("two folders have one owner")
	}
}

// doctor asks Ready. What stops the first job must be a problem there, in words that help.
func TestReady(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
case "$1 $2" in
"version "*) echo "$FAKE_VERSION" ;;
"info "*) echo "{\"runc\":{}$FAKE_RUNTIME}" ;;
"network inspect") case "$*" in *bridge*) ;; *) echo "network $3 not found" >&2; exit 1;; esac ;;
esac
`), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for name, c := range map[string]struct{ version, runtime, network, set, want string }{
		"good":            {"28.0.1", "", "bridge", "default", ""},
		"good with runsc": {"29.1.0", `,"runsc":{}`, "bridge", "gvisor", ""},
		"old Docker":      {"27.5.1", "", "bridge", "default", "28"},
		"no network":      {"28.0.1", "", "nosuch", "default", "nosuch"},
		"no runsc":        {"28.0.1", "", "bridge", "gvisor", "runsc"},
	} {
		t.Setenv("FAKE_VERSION", c.version)
		t.Setenv("FAKE_RUNTIME", c.runtime)
		err := Docker{&core{set: settings{AllowHosts: []string{"a.example"}, Network: c.network, Runtime: c.set}}}.Ready(t.Context(), "worker")
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// With Compose the image of the router comes from a variable, and its proxies have to be the same release.
func TestProxyImageOfTheRelease(t *testing.T) {
	for _, c := range []struct{ variable, setting, want string }{{"", "", "proofmill:latest"}, {"reg/proofmill:2", "", "reg/proofmill:2"}, {"reg/proofmill:2", "own:1", "own:1"}} {
		t.Setenv("PROOFMILL_IMAGE", c.variable)
		k, err := newCore(ports.Env{Settings: map[string]any{"proxy_image": c.setting}})
		if err != nil || k.set.ProxyImage != c.want {
			t.Errorf("%+v: %v %v", c, k.set.ProxyImage, err)
		}
	}
}

// A Docker that hangs takes the call and never answers. The job must hear of it, and try again later.
func TestADockerThatHangsIsNotReady(t *testing.T) {
	defer func(old time.Duration) { readyLimit = old }(readyLimit)
	readyLimit = time.Second
	for _, hangs := range []string{"version", "image"} {
		dir := t.TempDir()
		text := "#!/bin/sh\ncase $1 in " + hangs + ") exec sleep 600;; version) echo 28.0.0;; esac\n"
		if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		ended := make(chan error, 1)
		go func() { ended <- (Docker{}).Ready(t.Context(), "worker") }()
		if err, ok := waittest.ReceiveWithin(ended, waittest.HangGuard); !ok || err == nil || ports.IsFinal(err) {
			t.Errorf("docker %s hangs: ended %v: %v", hangs, ok, err)
		}
	}
}
