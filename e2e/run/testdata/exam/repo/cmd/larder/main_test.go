package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tests run the real program, built once.
var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "larder-test")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "larder")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func larderCmd(t *testing.T, file string, args ...string) (string, int) {
	t.Helper()
	out, err := exec.Command(binary, append([]string{"--file", file}, args...)...).CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(out), 0
}

func TestAddAndList(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	if out, code := larderCmd(t, file, "add", "rice", "500", "--unit", "g"); code != 0 {
		t.Fatalf("add: %d %s", code, out)
	}
	larderCmd(t, file, "add", "beans", "3")
	out, code := larderCmd(t, file, "list")
	if code != 0 {
		t.Fatalf("list: %d %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "beans") || !strings.Contains(lines[1], "500 g") {
		t.Fatalf("unexpected list:\n%s", out)
	}
}

// Things that ran out stay on the list, it doubles as the reminder to restock.
func TestListShowsUsedUpItems(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	larderCmd(t, file, "add", "eggs", "2")
	larderCmd(t, file, "use", "eggs", "2")
	out, _ := larderCmd(t, file, "list")
	if !regexp.MustCompile(`(?m)^eggs\s+0\b`).MatchString(out) {
		t.Fatalf("used up item missing from list:\n%s", out)
	}
}

func TestExitCodes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"list"}, 0},
		{[]string{"remove", "nothing"}, 1},
		{[]string{"add", "x", "many"}, 2},
		{[]string{"dance"}, 2},
		{nil, 2},
	}
	for _, c := range cases {
		if out, code := larderCmd(t, file, c.args...); code != c.want {
			t.Errorf("%v: exit %d, want %d\n%s", c.args, code, c.want, out)
		}
	}
}
