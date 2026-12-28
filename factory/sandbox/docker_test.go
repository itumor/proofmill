package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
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
