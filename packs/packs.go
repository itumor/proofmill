// Package packs holds what the factory knows about a language or tool: tests, deeper checks,
// policy, prompts and skills. A pack is a folder with a pack.yaml, so a company adds its own
// without a line of Go.
package packs

import (
	"bytes"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

//go:embed images.yaml common policy go node python terraform helm ansible
var builtin embed.FS

type Pack struct {
	Name    string   `yaml:"name"`
	When    []string `yaml:"when"`    // the pack is used when a file of the repo matches
	Restore []string `yaml:"restore"` // test files, which come from the base when tests run
	Config  []string `yaml:"config"`  // settings of test and scan tools, which always come from the base
	Tests   []Test   `yaml:"tests"`
	Checks  []Check  `yaml:"checks"`
	// Scenarios are files that a person wrote to judge every change. Only a repo has them, in its
	// .proofmill/checks.yaml.
	Scenarios []string `yaml:"scenarios"`
	FS        fs.FS    `yaml:"-"` // the folder of the pack
}

// Test is a command that ends with 0 when all is well.
type Test struct {
	Name  string `yaml:"name"`
	Image string `yaml:"image"` // a name from images.yaml or an image; empty: the writer's image
	Run   string `yaml:"run"`
	// Passed is a pattern for grep -E that matches one line for each passed test. With it, a
	// test that passed before the change must still be there.
	Passed string `yaml:"passed"`
	// Files are the files that the command takes. A new one with the name of a test must bring a
	// test that passes, or a person has to look.
	Files []string `yaml:"files"`
}

// Check is a deeper check. A step fails with an exit code other than 0. Findings go, one on each
// line and without line numbers, to .proofmill-run/out/findings; only those that the base does
// not have count. What a check could not look at goes to .proofmill-run/out/skipped, and a person
// sees it. The steps after the first see only .proofmill-run.
//
// A first step that fails in the base as well does not fit the repo and is skipped, unless it ends
// with Broken: then the check itself does not work.
type Check struct {
	Name  string   `yaml:"name"`
	When  []string `yaml:"when"`
	Steps []Step   `yaml:"steps"`
}

// Broken is the exit code of a check whose own rules cannot be used.
const Broken = 4

// UsualTests are test files that every repo is likely to have, for repos without a pack.
var UsualTests = []string{"*_test.*", "test_*.*", "*.test.*", "*.spec.[jt]s", "*.spec.[jt]sx", "*.spec.[cm][jt]s", "*_spec.rb", "test.sh", "tests.sh", "test/", "tests/", "__tests__/", "testdata/", "conftest.py"}

type Step struct {
	Image string `yaml:"image"`
	Run   string `yaml:"run"`
}

var plain = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Load returns the named packs with the common one in front. A name with a slash is a folder,
// relative to dir. No names, no packs.
func Load(dir string, names []string) ([]Pack, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var out []Pack
	for _, name := range append([]string{"common"}, names...) {
		var folder fs.FS
		switch {
		case plain.MatchString(name):
			folder, _ = fs.Sub(builtin, name)
		case strings.HasPrefix(name, "./"), filepath.IsAbs(name):
			if !filepath.IsAbs(name) {
				name = filepath.Join(dir, name)
			}
			folder = os.DirFS(name)
		default:
			return nil, fmt.Errorf("%q is no pack name; a folder starts with ./", name)
		}
		b, err := fs.ReadFile(folder, "pack.yaml")
		if err != nil {
			return nil, fmt.Errorf("no pack %q", name)
		}
		p, err := Parse(b, folder)
		if err != nil {
			return nil, fmt.Errorf("pack %s: %w", name, err)
		}
		if len(p.Scenarios) > 0 {
			return nil, fmt.Errorf("pack %s: scenarios belong in .proofmill/checks.yaml of a repo", name)
		}
		out = append(out, p)
	}
	return out, nil
}

// Parse reads a pack.yaml and refuses fields it does not know.
func Parse(b []byte, folder fs.FS) (Pack, error) {
	p := Pack{FS: folder}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&p); err != nil && err != io.EOF {
		return p, err
	}
	for _, t := range p.Tests {
		if t.Name == "" || strings.TrimSpace(t.Run) == "" {
			return p, fmt.Errorf("a test needs name and run")
		}
	}
	for _, c := range p.Checks {
		if c.Name == "" || len(c.Steps) == 0 || slices.ContainsFunc(c.Steps, func(s Step) bool { return strings.TrimSpace(s.Run) == "" }) {
			return p, fmt.Errorf("a check needs name and steps with run")
		}
	}
	for i, f := range p.Scenarios {
		if !fs.ValidPath(f) || f == "." || f[0] == '-' || strings.ContainsAny(f, "*?[]\\") || strings.ContainsFunc(f, unicode.IsControl) {
			return p, fmt.Errorf("the scenario %q is no path of one file in the repo, such as .proofmill/scenarios/login.sh", f)
		}
		if slices.Contains(p.Scenarios[:i], f) {
			return p, fmt.Errorf("the scenario %q is there twice", f)
		}
	}
	return p, nil
}

// Images returns the pinned images by name. over comes from the images setting of a feature.
func Images(over any) (map[string]string, error) {
	b, err := builtin.ReadFile("images.yaml")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if over == nil {
		return out, nil
	}
	m, ok := over.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("images must be a map of names to images")
	}
	for name, v := range m {
		ref, ok := v.(string)
		if !ok || ref == "" {
			return nil, fmt.Errorf("image %s is not a text", name)
		}
		out[name] = ref
	}
	return out, nil
}

// Text joins what the packs say for one use: plan, write or review. The writer also gets the skills.
func Text(list []Pack, use string) string {
	var b strings.Builder
	for _, p := range list {
		files := []string{"prompts/" + use + ".md"}
		if use == "write" {
			skills, _ := fs.Glob(p.FS, "skills/*/SKILL.md")
			files = append(files, skills...)
		}
		for i, f := range files {
			text, err := fs.ReadFile(p.FS, f)
			if err != nil {
				continue
			}
			if i == 0 {
				fmt.Fprintf(&b, "\n## Pack %s\n\n", p.Name)
			} else {
				b.WriteString("\n")
			}
			b.Write(bytes.TrimSpace(text))
			b.WriteString("\n")
		}
	}
	return b.String()
}

// Match reports whether a file matches one pattern. "x/" is a folder anywhere, "*.go" a file name
// anywhere. A slash in front binds the pattern to the root of the repo.
func Match(file string, patterns []string) bool {
	for _, p := range patterns {
		rooted := strings.HasPrefix(p, "/")
		p = strings.TrimPrefix(p, "/")
		if folder, ok := strings.CutSuffix(p, "/"); ok {
			if strings.HasPrefix(file, folder+"/") || (!rooted && strings.Contains(file, "/"+folder+"/")) {
				return true
			}
			continue
		}
		name := file
		if !rooted && !strings.Contains(p, "/") {
			name = path.Base(file)
		}
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// Builtin returns the names of the packs that come with the program, without the common one, which
// every route with a pack gets.
func Builtin() []string {
	var out []string
	files, _ := fs.Glob(builtin, "*/pack.yaml")
	for _, f := range files {
		if name := path.Dir(f); name != "common" {
			out = append(out, name)
		}
	}
	return out
}

// Names returns the image names in order.
func Names(images map[string]string) []string { return slices.Sorted(maps.Keys(images)) }
