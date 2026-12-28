package exam

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "exam")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "larder")
	if out, err := exec.Command("go", "build", "-o", bin, "example.com/larder/cmd/larder").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	out, err string
	code     int
}

// run calls the program on the given pantry file, with the clock in UTC.
func run(t *testing.T, file string, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--file", file}, args...)...)
	cmd.Env = append(os.Environ(), "TZ=UTC", "LARDER_FILE=")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	r := result{out: out.String(), err: errOut.String()}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		r.code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

func ok(t *testing.T, file string, args ...string) string {
	t.Helper()
	r := run(t, file, args...)
	if r.code != 0 {
		t.Fatalf("%v: exit %d\n%s%s", args, r.code, r.out, r.err)
	}
	return r.out
}

// line returns the line of out that starts with the given item name.
func line(out, name string) string {
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == name {
			return l
		}
	}
	return ""
}

func pantry(t *testing.T) string {
	return filepath.Join(t.TempDir(), "pantry.json")
}

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
