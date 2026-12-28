package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// The router belongs to another workstream. Until docs/factory/run/router.patch is merged, the
// tests build from a copy of the tree with the patch. Afterwards they build from the same tree.
var tree = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "proofmill-tree-")
	if err != nil {
		return "", err
	}
	built.Store(true)
	out, err := exec.Command("sh", "-euc", `cd ../..
git ls-files -coz --exclude-standard | xargs -0 sh -c 'for f; do [ -e "$f" ] && printf "%s\0" "$f"; done' sh | tar --null -T - -cf - | tar -xf - -C "$0"
cd "$0" && git init -q . && patch=docs/factory/run/router.patch
git apply -R --check "$patch" 2>/dev/null || git apply "$patch"`, dir).CombinedOutput()
	if err != nil {
		return string(out), err
	}
	return dir, nil
})

var binary = sync.OnceValues(func() (string, error) {
	dir, err := tree()
	if err != nil {
		return dir, err
	}
	bin := filepath.Join(dir, "bin", "proofmill")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/sortie")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return string(out), err
	}
	return bin, nil
})

var factoryImage = sync.OnceValues(func() (string, error) {
	const name = "proofmill:run-test"
	dir, err := tree()
	if err != nil {
		return dir, err
	}
	cmd := exec.Command("docker", "build", "-q", "-f", "deploy/Dockerfile", "-t", name, "--label", label, ".")
	cmd.Dir = dir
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
