package exam

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"example.com/larder/cli"
)

func call(args ...string) (string, string, int) {
	var out, errOut bytes.Buffer
	code := cli.Run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestRun(t *testing.T) {
	t.Setenv("LARDER_FILE", "")
	f := filepath.Join(t.TempDir(), "p.json")
	for range 2 {
		if _, errOut, code := call("--file", f, "add", "eggs", "3"); code != 0 {
			t.Fatalf("add: %d %s", code, errOut)
		}
	}
	out, errOut, code := call("--file", f, "list")
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "eggs") || !strings.Contains(out, "6") {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
	if _, errOut, code := call("--file", f, "expiring", "--days", "2"); code != 0 {
		t.Fatalf("expiring: %d %s", code, errOut)
	}

	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"--file", f, "remove", "nothing"}, 1},
		{[]string{"--file", f, "dance"}, 2},
		{[]string{"--file", f, "list", "--nope"}, 2},
		{[]string{"--nope", "list"}, 2},
		{[]string{"--file", f, "add", "x", "many"}, 2},
		{nil, 2},
	} {
		out, errOut, code := call(c.args...)
		if code != c.code || out != "" || errOut == "" {
			t.Errorf("%v: code %d out %q err %q, want code %d and only an error", c.args, code, out, errOut, c.code)
		}
	}
}

func TestRunReadsEnvironment(t *testing.T) {
	f := filepath.Join(t.TempDir(), "env.json")
	t.Setenv("LARDER_FILE", f)
	if _, errOut, code := call("add", "tea", "1"); code != 0 {
		t.Fatalf("add: %d %s", code, errOut)
	}
	if out, _, _ := call("--file", f, "list"); !strings.HasPrefix(out, "tea") {
		t.Fatalf("got %q", out)
	}
}

func TestCommandUsesPackage(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, "example.com/larder/cmd/larder").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Fields(string(out)), "example.com/larder/cli") {
		t.Fatalf("cmd/larder does not use the cli package: %s", out)
	}
}
