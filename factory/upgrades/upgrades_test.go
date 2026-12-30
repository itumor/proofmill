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
	"sync"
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

// server is a module proxy. A value holds the releases of a module, or after "latest " what it has without
// one. It returns the modules that were asked for.
func server(t *testing.T, versions map[string]string) *[]string {
	t.Helper()
	asked := &[]string{}
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, what, _ := strings.Cut(r.URL.Path, "/@")
		mu.Lock()
		*asked = append(*asked, name)
		mu.Unlock()
		latest, only := strings.CutPrefix(versions[name], "latest ")
		switch {
		case versions[name] == "":
			http.NotFound(w, r)
		case versions[name] == "broken":
			http.Error(w, "no", http.StatusInternalServerError)
		case what == "latest":
			fmt.Fprintf(w, `{"Version":%q}`, latest)
		case !only:
			fmt.Fprint(w, strings.ReplaceAll(versions[name], " ", "\n"))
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
	write(t, dir, "go.mod", goMod+`
require (
	example.com/gap v1.0.0
	example.com/gone v1.0.0
	example.com/grown v2.0.0+incompatible
	example.com/untagged v0.0.0-20200101000000-0123456789ab
	gopkg.in/inf.v0 v0.9.1
	gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405
)
`)
	versions := map[string]string{
		"/example.com/lib": "v1.1.0 v1.10.0 v1.4.0 v1.11.0-rc.1 v1.2.0", "/example.com/lib/v2": "v2.0.1", "/example.com/lib/v3": "v3.1.0",
		"/example.com/!old": "v1.0.0 v0.9.0 v0.3.0", // capital letters are escaped
		"/gopkg.in/yaml.v3": "v3.0.1", "/gopkg.in/yaml.v4": "v4.0.0",
		"/gopkg.in/check.v1": "latest v1.0.0-20201130134442-10cb98267c6c",
		"/gopkg.in/inf.v0":   "v0.9.1", "/gopkg.in/inf.v1": "v1.0.0",
		"/example.com/gap": "v1.0.0", "/example.com/gap/v5": "v5.0.0",
		"/example.com/grown": "v2.0.0+incompatible", "/example.com/grown/v2": "v2.1.0",
		"/example.com/untagged": "latest v0.0.0-20240101000000-0123456789ab",
		"/example.com/fork":     "v1.9.0", "/example.com/deep": "v1.9.0", "/private.example/x": "v1.9.0",
	}
	asked := server(t, versions)
	out, err := upgrades(t, dir, "--latest")
	want := `go.mod  example.com/lib  v1.2.0  newer: v1.10.0  new major version, for a person: example.com/lib/v3 v3.1.0
go.mod  example.com/Old  v0.3.0  newer: v0.9.0  new major version, for a person: example.com/Old v1.0.0
go.mod  gopkg.in/yaml.v3  v3.0.1  new major version, for a person: gopkg.in/yaml.v4 v4.0.0
go.mod  private.example/x  v1.0.0  private, not looked up
go.mod  example.com/deep  v1.0.0  indirect
go.mod  example.com/fork  v1.0.0  not upgradable
go.mod  example.com/gap  v1.0.0  new major version, for a person: example.com/gap/v5 v5.0.0
go.mod  example.com/gone  v1.0.0  no version known
go.mod  example.com/grown  v2.0.0+incompatible  new major version, for a person: example.com/grown/v2 v2.1.0
go.mod  example.com/untagged  v0.0.0-20200101000000-0123456789ab  newer: v0.0.0-20240101000000-0123456789ab
go.mod  gopkg.in/inf.v0  v0.9.1  new major version, for a person: gopkg.in/inf.v1 v1.0.0
go.mod  gopkg.in/check.v1  v0.0.0-20161208181325-20d25e280405  newer: v1.0.0-20201130134442-10cb98267c6c
`
	if out != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("a module that the proxy does not have gave %v", err)
	}
	if slices.ContainsFunc(*asked, func(p string) bool { return strings.Contains(p, "private") || strings.Contains(p, "fork") }) {
		t.Errorf("the proxy saw a private or a replaced module: %v", *asked)
	}

	versions["/gopkg.in/yaml.v3"] = "broken"
	if out, err = upgrades(t, dir, "--latest"); err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(out, "yaml.v3  v3.0.1  not looked up") {
		t.Errorf("a proxy that fails gave %v and\n%s", err, out)
	}
}

func TestAsksTheNextProxy(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module x\n\nrequire example.com/lib v1.0.0\n")
	server(t, map[string]string{"/example.com/lib": "v1.1.0"})
	second := os.Getenv("GOPROXY")
	server(t, nil)
	first, _, _ := strings.Cut(os.Getenv("GOPROXY"), ",")
	t.Setenv("GOPROXY", first+","+second)
	if out, err := upgrades(t, dir, "--latest"); err != nil || !strings.Contains(out, "newer: v1.1.0") {
		t.Errorf("got %v and %s", err, out)
	}
}

// The go in PATH can be a version manager that starts what a file of the current folder names.
func TestRepoChoosesNoProgram(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	write(t, bin, "go", "#!/bin/sh\necho \"$PWD $GOTOOLCHAIN\" > \"$LOG\"\necho '{\"GOPROXY\":\"off\"}'\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "go.mod", goMod)
	log := filepath.Join(bin, "log")
	t.Setenv("LOG", log)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if _, err := upgrades(t, dir, "--latest"); err == nil {
		t.Error("the settings of go were not used")
	}
	if b, err := os.ReadFile(log); err != nil || string(b) != "/ local\n" {
		t.Errorf("go ran with %q, %v", b, err)
	}
}

// What --json prints has to be a list that detect turns into drafts, without a new major version.
func TestFindingsAreDrafts(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	server(t, map[string]string{"/example.com/lib": "v1.4.0", "/example.com/lib/v2": "v2.0.0", "/example.com/!old": "v1.0.0", "/gopkg.in/yaml.v3": "v3.0.1"})
	out, err := upgrades(t, dir, "--latest", "--json")
	if err != nil || strings.Contains(out, "`") { // features.clarify stops a ticket for a term in backticks
		t.Fatalf("got %v and\n%s", err, out)
	}
	tickets, err := intake.Detect([]byte(out), []string{"upgrades"})
	if err != nil || len(tickets) != 1 || tickets[0].Title != "Upgrade example.com/lib from v1.2.0 to v1.4.0 in go.mod" {
		t.Errorf("got %v, %v from\n%s", tickets, err, out)
	}
	if out, err = upgrades(t, dir, "--json"); err == nil || out != "" {
		t.Errorf("--json without --latest gave %v and %q", err, out)
	}
	server(t, map[string]string{"/example.com/lib": "v1.2.0", "/example.com/!old": "v0.3.0", "/gopkg.in/yaml.v3": "v3.0.1"})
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
	write(t, dir, "c/go.mod", "module x\n\nrequire \"example.com/a  v9.9.9  newer: v10\" v1.0.0\n")
	write(t, dir, "d  v1/go.mod", "module x\n\nrequire example.com/d v1.0.0\n")
	if err := os.MkdirAll(filepath.Join(dir, "e"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../b/go.mod", filepath.Join(dir, "e", "go.mod")); err != nil {
		t.Fatal(err)
	}
	out, err = upgrades(t, dir)
	if want := "b/go.mod  example.com/lib  v1.0.0\n\"d  v1/go.mod\"  example.com/d  v1.0.0\n"; out != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if err == nil || !strings.Contains(err.Error(), "no path of a module") || !strings.Contains(err.Error(), "e/go.mod is a link") {
		t.Errorf("the error leaves something out: %v", err)
	}
	if _, err := upgrades(t, dir, "extra"); err == nil {
		t.Error("an unknown word was ignored")
	}
}

func TestNoProxy(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", goMod)
	for _, v := range []string{"off", "direct", ",", "|", "file:///x"} {
		t.Setenv("GOPROXY", v)
		if _, err := upgrades(t, dir, "--latest"); err == nil {
			t.Errorf("GOPROXY=%s gave no error", v)
		}
	}
}
