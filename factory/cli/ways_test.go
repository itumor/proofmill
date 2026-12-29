package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func init() {
	ports.Register("model_choice", "guest", func(ports.Env) (ports.Models, error) { return guest{}, nil })
	ports.Describe("guest", ports.Way{Title: "With a guest", About: "A test.", Estimated: true, Roles: []string{"writer"},
		Needs: func(ports.Env) []string {
			if os.Getenv("PROOFMILL_TEST_DOOR") != "" {
				return nil
			}
			return []string{"Open the door."}
		}})
}

type guest struct{}

func (guest) Worker(string) (ports.Worker, error) {
	return ports.Worker{Image: "alpine", Command: []string{"true"}, Model: "guest"}, nil
}

func TestDoctorSaysWhatAWayNeeds(t *testing.T) {
	const own = "  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }\n"
	for name, c := range map[string]struct{ choice, door, want string }{
		"ready (control)":  {"roles: { writer: guest }", "open", ""},
		"not ready":        {"provider: guest", "", "Open the door."},
		"for one role":     {"roles: { writer: guest }", "", "Open the door."},
		"it does not fit":  {"roles: { writer: guest, reviewer: guest }", "open", "The reviewer cannot reach its model with \"With a guest\", which works only for: writer."},
		"no such provider": {"provider: gest", "", "gest"},
	} {
		t.Setenv("PROOFMILL_TEST_DOOR", c.door)
		text := strings.Replace(sound, own, "  sandbox: { on: true, provider: docker }\n  model_choice: { on: true, "+c.choice+" }\n", 1)
		list := strings.Join(problems(t.Context(), loaded(t, configured(t, text)), t.TempDir(), true), "\n")
		if (c.want == "") != (list == "") || !strings.Contains(list, c.want) {
			t.Errorf("%s: %q", name, list)
		}
	}
}

// The way changes from the next job on, like a model.
func TestARunFollowsTheWay(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_DOOR", "open")
	l, file, _ := under(t, modelled)
	first := l.newest()
	os.WriteFile(file, []byte(strings.Replace(modelled, "features:\n", "features:\n  model_choice: { on: true, provider: guest }\n", 1)), 0o600)
	second := l.newest()
	if second.Way("writer") != "guest" || first.Way("writer") != "builtin" {
		t.Error(second.Ways(), first.Ways())
	}
	if l.newest() != second {
		t.Error("control: nothing changed since")
	}
}

// claude puts a program with that name first in the PATH. It writes down how it was called.
func claude(t *testing.T, exit string) (called func() string) {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\necho \"$*\" > '"+dir+"/called'\npwd -P >> '"+dir+"/called'\nexit "+exit+"\n"), 0o700)
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "called")); return string(b) }
}

func TestOpen(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	t.Chdir(t.TempDir()) // without a config
	data, home := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	kept := filepath.Join(data, "transcripts", "SHOP-1", "writer.jsonl")
	os.MkdirAll(filepath.Dir(kept), 0o700)
	os.WriteFile(kept, []byte(`{"type":"user","sessionId":"`+id+`","message":{"content":"Fix it"}}`+"\n"), 0o600)
	open := func(args ...string) error {
		return run(t.Context(), append([]string{"--data", data, "open"}, args...), nil)
	}
	called := claude(t, "0")
	for want, args := range map[string][]string{
		"--desktop --resume " + id + "\n": {"SHOP-1"},
		"--resume " + id + "\n":           {"SHOP-1", "--terminal", "--role", "writer"},
	} {
		if err := open(args...); err != nil || !strings.HasPrefix(called(), want) || !strings.Contains(called(), "open/SHOP-1-writer") {
			t.Errorf("%q: %v %q", args, err, called())
		}
	}
	for want, args := range map[string][]string{
		"needs the name of a job": {}, "one job": {"SHOP-1", "SHOP-2"}, "no transcript of the reviewer": {"SHOP-1", "--role", "reviewer"},
		"no transcript of the writer of SHOP-9": {"SHOP-9"}, "no name of a job": {"../SHOP-1"}, "no name": {"SHOP-1", "--role", "../x"},
	} {
		if err := open(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", args, err)
		}
	}
	claude(t, "1")
	if err := open("SHOP-1"); err == nil || !strings.Contains(err.Error(), "--terminal") {
		t.Error("Desktop refuses, and nobody says what else to do:", err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := open("SHOP-1"); err == nil || !strings.Contains(err.Error(), "install Claude Code") {
		t.Error(err)
	}
}
