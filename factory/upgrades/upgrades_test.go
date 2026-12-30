package upgrades

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/intake"
)

const goMod = `module example.com/app

go 1.26

require (
	example.com/lib v1.2.0
	example.com/Old v0.3.0
	gopkg.in/yaml.v3 v3.0.1
	private.example/x v1.0.0
)

require example.com/deep v1.0.0 // indirect

require example.com/fork v1.0.0

replace example.com/fork => ../fork
`

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// upgrades runs the registered command in dir and returns what it prints.
func upgrades(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	t.Chdir(dir)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	failed := command.All["upgrades"].Run(t.Context(), command.Env{}, args)
	os.Stdout = old
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), failed
}

// server is a module proxy. It returns the paths that were asked for.
func server(t *testing.T, versions map[string]string) *[]string {
	t.Helper()
	asked := &[]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(r.URL.Path, "/@latest")
		*asked = append(*asked, name)
		switch v := versions[name]; v {
		case "":
			http.NotFound(w, r)
		case "broken":
			http.Error(w, "no", http.StatusInternalServerError)
		default:
			fmt.Fprintf(w, `{"Version":%q}`, v)
		}
	}))
	t.Cleanup(s.Close)
	t.Setenv("GOPROXY", s.URL+",direct")
	t.Setenv("GONOPROXY", "private.example")
	return asked
}

func TestListsEachRequirement(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	write(t, dir, "tools/go.mod", "module example.com/tools\n\nrequire example.com/lib v1.1.0\n")
	for _, skipped := range []string{"vendor/a", "node_modules/a", "testdata/a", ".git/a"} {
		write(t, dir, skipped+"/go.mod", "module x\n\nrequire example.com/skipped v1.0.0\n")
	}
	outside := t.TempDir()
	write(t, outside, "go.mod", "module x\n\nrequire example.com/outside v1.0.0\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	asked := server(t, nil)
	out, err := upgrades(t, dir)
	want := `go.mod  example.com/lib  v1.2.0
go.mod  example.com/Old  v0.3.0
go.mod  gopkg.in/yaml.v3  v3.0.1
go.mod  private.example/x  v1.0.0
go.mod  example.com/deep  v1.0.0  indirect
go.mod  example.com/fork  v1.0.0  not upgradable
tools/go.mod  example.com/lib  v1.1.0
`
	if err != nil || out != want {
		t.Errorf("got %v and\n%s\nwant\n%s", err, out, want)
	}
	if len(*asked) > 0 {
		t.Errorf("without --latest the proxy was asked for %v", *asked)
	}
}

func TestLatest(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	versions := map[string]string{
		"/example.com/lib": "v1.4.0", "/example.com/lib/v2": "v2.0.1", "/example.com/lib/v3": "v3.1.0",
		"/example.com/!old": "v1.0.0", // capital letters are escaped
		"/gopkg.in/yaml.v3": "v3.0.1", "/gopkg.in/yaml.v4": "v4.0.0",
		"/example.com/fork": "v1.9.0", "/example.com/deep": "v1.9.0", "/private.example/x": "v1.9.0",
	}
	asked := server(t, versions)
	out, err := upgrades(t, dir, "--latest")
	want := `go.mod  example.com/lib  v1.2.0  newer: v1.4.0  new major version, for a person: example.com/lib/v3 v3.1.0
go.mod  example.com/Old  v0.3.0  new major version, for a person: example.com/Old v1.0.0
go.mod  gopkg.in/yaml.v3  v3.0.1  new major version, for a person: gopkg.in/yaml.v4 v4.0.0
go.mod  private.example/x  v1.0.0
go.mod  example.com/deep  v1.0.0  indirect
go.mod  example.com/fork  v1.0.0  not upgradable
`
	if err != nil || out != want {
		t.Errorf("got %v and\n%s\nwant\n%s", err, out, want)
	}
	if slices.ContainsFunc(*asked, func(p string) bool { return strings.Contains(p, "private") || strings.Contains(p, "fork") }) {
		t.Errorf("the proxy saw a private or a replaced module: %v", *asked)
	}

	versions["/gopkg.in/yaml.v3"] = "broken"
	out, err = upgrades(t, dir, "--latest")
	if err == nil || !strings.Contains(err.Error(), "not complete") || !strings.Contains(out, "newer: v1.4.0") {
		t.Errorf("a proxy that fails half way gave %v and\n%s", err, out)
	}
}

// What --json prints has to be a list that detect turns into drafts, without a new major version.
func TestFindingsAreDrafts(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	server(t, map[string]string{"/example.com/lib": "v1.4.0", "/example.com/lib/v2": "v2.0.0", "/example.com/!old": "v1.0.0"})
	out, err := upgrades(t, dir, "--latest", "--json")
	if err != nil {
		t.Fatal(err)
	}
	tickets, err := intake.Detect([]byte(out), []string{"upgrades"})
	if err != nil || len(tickets) != 1 || tickets[0].Title != "Upgrade example.com/lib from v1.2.0 to v1.4.0 in go.mod" {
		t.Errorf("got %v, %v from\n%s", tickets, err, out)
	}
	if out, err = upgrades(t, dir, "--json"); err == nil || out != "" {
		t.Errorf("--json without --latest gave %v and %q", err, out)
	}
	server(t, nil)
	out, err = upgrades(t, dir, "--latest", "--json")
	if none := []Finding(nil); err != nil || json.Unmarshal([]byte(out), &none) != nil || none == nil {
		t.Errorf("nothing to upgrade gave %v and %q, not an empty list", err, out)
	}
}

func TestProblemsAreNotAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	if _, err := upgrades(t, dir); err == nil {
		t.Error("a folder without a go.mod gave no error")
	}
	write(t, dir, "a/go.mod", "module x\n\nnonsense \x1b[2J\n")
	write(t, dir, "b/go.mod", "module x\n\nrequire example.com/lib v1.0.0\n")
	out, err := upgrades(t, dir)
	if err == nil || strings.Contains(err.Error(), "\x1b") || !strings.Contains(out, "example.com/lib") {
		t.Errorf("a broken go.mod gave %v and\n%s", err, out)
	}
	if _, err := upgrades(t, dir, "extra"); err == nil {
		t.Error("an unknown word was ignored")
	}
}

func TestNoProxy(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	for _, v := range []string{"off", "direct"} {
		t.Setenv("GOPROXY", v)
		if _, err := upgrades(t, dir, "--latest"); err == nil {
			t.Errorf("GOPROXY=%s gave no error", v)
		}
	}
}
