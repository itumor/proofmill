package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
)

var (
	fenced = regexp.MustCompile("(?ms)^```yaml\n(version: 1\n.*?)^```")
	linked = regexp.MustCompile(`\]\(([^)#\s]+)(#[^)]*)?\)`)
)

// Every complete factory.yaml in the guides has to load, and every link has to lead somewhere.
func TestGuides(t *testing.T) {
	root := filepath.Join("..", "..")
	pages, _ := filepath.Glob(filepath.Join(root, "docs", "factory", "*", "*.md"))
	for _, name := range []string{"README.md", "SECURITY.md", "CONTRIBUTING.md"} {
		pages = append(pages, filepath.Join(root, name))
	}
	examples := 0
	for _, page := range pages {
		text, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range fenced.FindAllStringSubmatch(string(text), -1) {
			examples++
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "company.pem"), nil, 0o600)
			file := filepath.Join(dir, "factory.yaml")
			os.WriteFile(file, []byte(m[1]), 0o600)
			c, err := config.Load(file)
			if err != nil {
				t.Errorf("%s: an example does not load: %v", page, err)
			} else if p := c.Problems(); len(p) > 0 {
				t.Errorf("%s: an example has problems: %v", page, p)
			}
		}
		for _, m := range linked.FindAllStringSubmatch(string(text), -1) {
			if strings.Contains(m[1], "://") || strings.HasPrefix(m[1], "mailto:") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(page), m[1])); err != nil {
				t.Errorf("%s: dead link %s", page, m[1])
			}
		}
	}
	if examples < 5 {
		t.Errorf("only %d examples found, so this test sees nothing", examples)
	}
}
