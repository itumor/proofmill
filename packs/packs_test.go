package packs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var named = []string{"go", "node", "python", "terraform", "helm", "ansible"}

func TestBuiltinPacks(t *testing.T) {
	images, err := Images(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, ref := range images {
		if !regexp.MustCompile(`^([^@\s]+:[^@\s]+@sha256:[0-9a-f]{64}|proofmill/[a-z]+:[0-9.]+)$`).MatchString(ref) {
			t.Errorf("image %s is neither pinned by tag and digest nor built here: %q", name, ref)
		}
	}
	for _, name := range named {
		list, err := Load(t.TempDir(), []string{name})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 2 || list[0].Name != "common" {
			t.Fatalf("%s: the common checks are missing", name)
		}
		p := list[1]
		if len(p.Tests) == 0 || len(p.Checks) == 0 || len(p.When) == 0 {
			t.Errorf("%s: a pack needs tests, checks and when", name)
		}
		var steps []Step
		for _, c := range p.Checks {
			steps = append(steps, c.Steps...)
		}
		for _, c := range p.Tests {
			steps = append(steps, Step{Image: c.Image, Run: c.Run})
			if _, err := regexp.Compile(c.Passed); err != nil {
				t.Error(name, err)
			}
		}
		for _, s := range steps {
			if images[s.Image] == "" {
				t.Errorf("%s uses image %q, which is not in images.yaml", name, s.Image)
			}
			// The pack may only plan. Nothing in it can change infrastructure.
			if regexp.MustCompile(`(?i)\b(apply|destroy|import|install|upgrade|uninstall|push)\b`).MatchString(s.Run) {
				t.Errorf("%s runs a command that changes something: %s", name, s.Run)
			}
		}
		for _, use := range []string{"plan", "write", "review"} {
			if !strings.Contains(Text([]Pack{p}, use), "## Pack "+name) {
				t.Errorf("%s has no text for %s", name, use)
			}
		}
		if skills, _ := fs.Glob(p.FS, "skills/*/SKILL.md"); len(skills) == 0 {
			t.Errorf("%s has no skill", name)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
	}
	write("company/pack.yaml", "name: company\nwhen: ['*']\ntests:\n  - { name: x, run: sh x.sh }\n")
	write("typo/pack.yaml", "name: typo\ntest: []\n")
	write("empty/pack.yaml", "name: empty\nchecks: [{ name: x, steps: [] }]\n")
	if l, err := Load(dir, []string{"./company", "go"}); err != nil || len(l) != 3 || l[1].Name != "company" {
		t.Error(l, err)
	}
	if l, err := Load(dir, nil); err != nil || len(l) != 0 {
		t.Error("no pack must mean no checks", l, err)
	}
	for _, bad := range []string{"nope", "./nope", "./typo", "./empty", "common/../go"} {
		if _, err := Load(dir, []string{bad}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if got, err := Images(map[string]any{"go": "local/go:1"}); err != nil || got["go"] != "local/go:1" {
		t.Error(got, err)
	}
	if _, err := Images(map[string]any{"go": 5}); err == nil {
		t.Error("a number is not an image")
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern string
		yes, no []string
	}{
		{"*_test.go", []string{"a_test.go", "x/y/a_test.go"}, []string{"a.go", "a_test.go/x"}},
		{"tests/", []string{"tests/a.py", "x/tests/b/c.py"}, []string{"mytests/a.py", "tests"}},
		{"/.proofmill/", []string{".proofmill/a", ".proofmill/b/c"}, []string{"x/.proofmill/a"}},
		{"/a/*.sh", []string{"a/x.sh"}, []string{"a/b/x.sh", "z/a/x.sh"}},
		{"conftest.py", []string{"conftest.py", "a/conftest.py"}, []string{"conftest.pyc"}},
	} {
		for _, f := range c.yes {
			if !Match(f, []string{c.pattern}) {
				t.Errorf("%s must match %s", c.pattern, f)
			}
		}
		if i := slices.IndexFunc(c.no, func(f string) bool { return Match(f, []string{c.pattern}) }); i >= 0 {
			t.Errorf("%s must not match %s", c.pattern, c.no[i])
		}
	}
}
