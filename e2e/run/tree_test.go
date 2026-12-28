package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var binary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "proofmill-run-")
	if err != nil {
		return "", err
	}
	atExit(func() { os.RemoveAll(dir) })
	bin := filepath.Join(dir, "proofmill")
	out, err := exec.Command("go", "build", "-o", bin, "../../cmd/sortie").CombinedOutput()
	if err != nil {
		return string(out), err
	}
	return bin, nil
})

var factoryImage = sync.OnceValues(func() (string, error) {
	name := "proofmill:run-test-" + random() // other worktrees run the same tests at the same time
	atExit(func() { exec.Command("docker", "rmi", name).Run() })
	cmd := exec.Command("docker", "build", "-q", "-f", "deploy/Dockerfile", "-t", name, "--label", label, ".")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		return string(out), err
	}
	return name, nil
})

func must(t testing.TB, f func() (string, error)) string {
	t.Helper()
	s, err := f()
	if err != nil {
		t.Fatal(err, s)
	}
	return s
}

func image(t testing.TB) string { t.Helper(); return must(t, factoryImage) }
