package judge

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each pack has a sample repo, a change that passes and planted changes that must not.
func TestPacks(t *testing.T) {
	for _, c := range []struct {
		pack, class string
		images      []string
		seen        []string          // evidence that the good change must have, each passed
		bad         map[string]string // folder of the change: what the reason must say
	}{
		{"go", "code", []string{"go", "gosec", "gitleaks"},
			[]string{"go: go test", "go: go test with the new tests", "go: go vet", "go: gosec", "common: secret scan"},
			map[string]string{"bad-test": `check "go: go test" failed`, "bad-check": "weak cryptographic primitive"}},
		{"node", "code", []string{"node", "browser", "gitleaks"},
			[]string{"node: node test", "node: node syntax", "node: browser"},
			map[string]string{"bad-test": `check "node: node test" failed`, "bad-check": "index.html: script error"}},
		{"python", "code", []string{"python", "bandit", "gitleaks"},
			[]string{"python: python tests", "python: bandit"},
			map[string]string{"bad-test": `check "python: python tests" failed`, "bad-check": "shell=True"}},
		{"terraform", "code", []string{"opentofu", "conftest", "gitleaks"},
			[]string{"terraform: tofu validate", "terraform: infrastructure plan"},
			map[string]string{"bad-test": `check "terraform: tofu validate" failed`, "bad-check": `queue[\"mails\"] is in the plan of the base and gone`}},
		{"helm", "code", []string{"helm", "conftest", "gitleaks"},
			[]string{"helm: helm lint", "helm: rendered manifests"},
			map[string]string{"bad-test": `check "helm: helm lint" failed`, "bad-check": "container shop is privileged"}},
		{"ansible", "code", []string{"ansible", "gitleaks"},
			[]string{"ansible: ansible syntax", "ansible: ansible-lint"},
			map[string]string{"bad-test": `check "ansible: ansible syntax" failed`, "bad-check": "command-instead-of-module"}},
	} {
		t.Run(c.pack, func(t *testing.T) {
			t.Parallel()
			needs(t, c.images...)
			dir := filepath.Join("testdata/samples", c.pack)
			change := func(name string) job {
				files := folder(t, filepath.Join(dir, name))
				return job{base: folder(t, filepath.Join(dir, "base")), packs: []string{c.pack}, worker: write(files),
					plan: plan(c.class, "test -s "+slices.Sorted(maps.Keys(files))[0], slices.Collect(maps.Keys(files))...)}
			}
			t.Run("good", func(t *testing.T) {
				t.Parallel()
				r := run(t, change("good"))
				r.passed(t)
				for _, name := range c.seen {
					if e := r.find(name); e.Result != "passed" || !strings.Contains(r.text, name+": passed") {
						t.Errorf("%s: %+v", name, e)
					}
				}
			})
			for name, want := range c.bad {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					run(t, change(name)).refused(t, want)
				})
			}
		})
	}
}
