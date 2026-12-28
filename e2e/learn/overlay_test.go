package learn

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// overlayBinary builds the program with the overlay loader. The loader belongs in the core, so until
// it is there the test adds it to a copy of the source.
func overlayBinary(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "proofmill")
	sh := func(script string) {
		t.Helper()
		c := exec.Command("sh", "-ec", script)
		c.Dir = root
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "factory/config/overlay.go")); err != nil {
		copied := t.TempDir()
		sh("git ls-files -z --cached --others --exclude-standard | tar --null -T - -cf - | tar -xf - -C '" + copied + "'")
		patch := filepath.Join(root, "docs/factory/learn/overlay-loader.patch")
		root = copied
		sh("GIT_CEILING_DIRECTORIES=\"$(dirname \"$PWD\")\" git apply '" + patch + "'")
	}
	sh("go build -o '" + bin + "' ./cmd/sortie && go test ./factory/config")
	return bin
}

func TestTheOverlayExample(t *testing.T) {
	t.Parallel()
	bin := overlayBinary(t)
	doctor := func(t *testing.T, change func(string) string) (string, error) {
		t.Helper()
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS("../../examples/overlay-company")); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "factory.yaml")
		text := change(readFile(t, file))
		write(t, file, text)
		c := exec.Command(bin, "--offline", "doctor")
		c.Dir, c.Env = dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := doctor(t, func(s string) string { return s }); err != nil {
		t.Fatalf("the example does not load: %v\n%s", err, out)
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"protected class of the factory above propose": {"docs: propose", "secrets: auto", "sets secrets to auto, but this class always stays at propose"},
		"protected class of the base above propose":    {"docs: propose", "billing: auto", "sets billing to auto, but this class always stays at propose"},
		"protected list replaced":                      {"extra_protected_classes: [cargo_manifest]", "protected_classes: [secrets]", "protected_classes"},
		"protected class removed":                      {"[cargo_manifest]", "['!secrets']", "only adds classes"},
		"gates off":                                    {"gates: { on: true,", "gates: { on: false,", "cannot be switched off"},
		"limit up":                                     {"open_requests: 2", "open_requests: 6", "can only go down"},
		"sandbox replaced":                             {"features:", "features:\n  sandbox: { on: true, provider: \"exec:./none\" }", "must keep the provider docker"},
		"repo of the base routed again":                {"harbor/tide-tables", "platform/lighthouse", "already has a route"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := doctor(t, func(s string) string {
				if strings.Count(s, c.old) != 1 {
					t.Fatalf("%q is not once in the example", c.old)
				}
				return strings.Replace(s, c.old, c.new, 1)
			})
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("want %q, got %v\n%s", c.want, err, out)
			}
		})
	}
}

func TestTheOverlayPolicyStopsAJob(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	// Two days, because midnight may pass during the test.
	now := time.Now().UTC()
	today := now.Format(time.DateOnly) + "\n" + now.AddDate(0, 0, 1).Format(time.DateOnly) + "\n"
	freeze := func(name, days string) (*job, string) {
		repo := s.repo(t, name, app)
		j := newJob(t, []string{repo}, ticket, fix, "", "  gates: { on: true, provider: \"exec:"+python()+" ./policy/freeze.py\" }\n")
		if err := os.CopyFS(j.dir+"/policy", os.DirFS("../../examples/overlay-company/policy")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(j.dir+"/policy/freeze.txt", []byte(days), 0o600); err != nil {
			t.Fatal(err)
		}
		return j, repo
	}
	j, repo := freeze("freeze", today)
	j.refused(t, "is a freeze day at Harbor Lantern", "run")
	if len(s.pulls(t, repo)) != 0 || len(s.branches(t, repo)) != 1 {
		t.Error("something reached the forge on a freeze day")
	}
	j, repo = freeze("nofreeze", "2001-01-01\n")
	j.must(t, "run")
	if len(s.pulls(t, repo)) != 1 {
		t.Error("the control has no request")
	}
	// A typing error in the list must not lift the freeze.
	j, repo = freeze("typo", "2026-13-01\n")
	j.refused(t, "", "run")
	if len(s.pulls(t, repo)) != 0 {
		t.Error("a broken list of days lifts the freeze")
	}
}
