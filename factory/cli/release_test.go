package cli

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release script in a copy of the repository. The programs are empty here, because their build
// takes minutes.
func TestRelease(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	sh := func(script string, env ...string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), env...)
		if _, err := os.Stat(repo); err == nil {
			cmd.Dir = repo
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// The files as they are now, so that the test also sees a change that has no commit yet.
	if out, err := sh(`cd ../.. && mkdir "$REPO" && cp -R scripts deploy go.mod LICENSE NOTICE THIRD_PARTY.md THIRD_PARTY_LICENSES.txt .gitignore "$REPO" && cd "$REPO" &&
		git init -q && git add -A && git -c user.name=a -c user.email=a@localhost commit -qm all`, "REPO="+repo); err != nil {
		t.Fatal(out)
	}
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip(err)
	}
	bin := t.TempDir()
	fake := `#!/bin/sh
case $1 in
build) while [ "$1" != -o ]; do shift; done; [ -z "$FAIL" ] && echo program >"$2" ;;
version) echo one; echo two ;;
*) exec "$REAL" "$@" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	path := "PATH=" + bin + ":" + os.Getenv("PATH")

	if out, err := sh("scripts/release.sh 0.1.0", path, "REAL="+real, "FAIL=1"); err == nil {
		t.Fatal("a failed build made a release:", out)
	}
	if out, err := sh("scripts/release.sh 9.9.9", path, "REAL="+real); err == nil || !strings.Contains(out, "Chart.yaml") {
		t.Error("the chart has another version than the release:", err, out)
	}
	// Neither failure is in the way of the next try.
	if out, err := sh("scripts/release.sh 0.1.0", path, "REAL="+real); err != nil {
		t.Fatal(err, out)
	}
	// The same bytes on a machine with another language and other settings of git, or the signature of
	// one does not fit the build of the other.
	if out, err := sh(`mv dist ../first && git config tar.umask 0077 && git config core.autocrlf true && scripts/release.sh 0.1.0 &&
		cmp ../first/SHA256SUMS dist/SHA256SUMS`, path, "REAL="+real, "LC_ALL=en_US.UTF-8"); err != nil {
		t.Error("another machine, another release:", out)
	}
	f, err := os.Open(filepath.Join(repo, "dist", "proofmill-0.1.0.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f) // Helm takes nothing else
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		names[h.Name] = true
	}
	if !names["proofmill/Chart.yaml"] || !names["proofmill/values.yaml"] {
		t.Error("the chart is not complete:", names)
	}
	sums, _ := os.ReadFile(filepath.Join(repo, "dist", "SHA256SUMS"))
	if n := strings.Count(string(sums), "\n"); n != 10 { // four programs, the chart, the modules, four licence files
		t.Errorf("%d sums:\n%s", n, sums)
	}
}

// The quickstart starts again without internet when both images are there.
func TestQuickstartOffline(t *testing.T) {
	bin := t.TempDir()
	fake := `#!/bin/sh
case $1 in
pull) echo "no internet" >&2; exit 1 ;;
run) echo "the forge starts" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "../../examples/quickstart/start.sh")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "the forge starts") {
		t.Errorf("%s", out)
	}
}
