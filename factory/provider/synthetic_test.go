package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/patch"
)

func joined(t *testing.T, seed uint64, count int) string {
	t.Helper()
	files, err := generate(seed, count, templates)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, f := range files {
		b.WriteString(f.name + "\n" + f.text)
	}
	return b.String()
}

func TestSyntheticSameSeedSameBytes(t *testing.T) {
	// The sum is fixed on purpose. When it changes, every set that somebody named by its seed is another one.
	const want = "b045ad8af5e8f4b739a4ba31e0690c5c3dfb44762a9a705b55973ad4e6c52c2d"
	one := joined(t, 1, 50)
	if got := patch.Sum([]byte(one)); got != want {
		t.Errorf("seed 1 gives %s, want %s", got, want)
	}
	if one != joined(t, 1, 50) {
		t.Error("the same seed gives two results")
	}
	joined(t, 1, maxPairs) // no name gets too long for the scan
	if one == joined(t, 2, 50) {
		t.Error("two seeds give the same result")
	}
}

func run(t *testing.T, args ...string) error {
	t.Helper()
	return command.All["synthetic"].Run(t.Context(), command.Env{}, args)
}

func names(t *testing.T, dir string) (list []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		list = append(list, e.Name())
	}
	return list
}

// All patches go through the check that the router uses, on the files that the command wrote. Each changes
// a file of its own, so one call of git tries them all.
func TestSyntheticPatchesApply(t *testing.T) {
	out := filepath.Join(t.TempDir(), "new")
	if err := run(t, "--seed", "1", "--count", "12", "--out", out); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(out, "repo")
	files := names(t, repo)
	if got := names(t, out); len(got) != 25 || len(files) != 12 {
		t.Fatalf("12 tickets, 12 patches and 12 files are not complete: %v %v", got, files)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var changes, tickets string
	for n := 1; n <= 12; n++ {
		change, ticket := read(fmt.Sprintf("SYN-%d.patch", n)), read(fmt.Sprintf("SYN-%d.json", n))
		_, file, _ := strings.Cut(change, "\n+++ b/")
		file, _, _ = strings.Cut(file, "\n")
		if !slices.Contains(files, file) || !strings.Contains(ticket, file) {
			t.Errorf("SYN-%d changes %q, which its ticket or the folder repo does not have", n, file)
		}
		changes, tickets = changes+change, tickets+ticket
	}
	for _, c := range templates {
		if !strings.Contains(tickets, strings.TrimPrefix(c.title, "{file}")) {
			t.Errorf("no ticket of the template %q was tried", c.title)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "before"}} {
		if _, err := patch.Git(t.Context(), repo, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	changed, err := patch.Apply(t.Context(), repo, []byte(changes), []string{"*.sh"}, nil)
	if err != nil || !slices.Equal(changed, files) {
		t.Errorf("the patches changed %v of %v: %v", changed, files, err)
	}
	if _, err := patch.Apply(t.Context(), repo, []byte(changes), []string{"*.sh"}, nil); err == nil { // the control
		t.Error("the patches apply twice, so this test would not notice a wrong file")
	}
}

func TestSyntheticRefusesRealLookingData(t *testing.T) {
	for name, text := range map[string]string{
		"email":            "ask eve" + "@" + "example.com",
		"token":            "use gh" + "p_" + strings.Repeat("Fake0", 8),
		"long word":        "use 0123456789abcdef",
		"other host":       "see https://shop.example.org/a",
		"address":          "see 192.0.2.1",
		"IPv6 address":     "see http://[2001:db8::1]/",
		"short password":   "password: Fake" + "1",
		"private key":      "-----BEGIN " + "PRIVATE KEY-----",
		"longer than ours": "see example.com.example.net",
	} {
		t.Run(name, func(t *testing.T) {
			for i := range 3 {
				bad := template{"{file} is wrong", "text", templates[0].patch}
				*[]*string{&bad.title, &bad.body, &bad.patch}[i] += " " + text
				// It is refused as a template, before it is known whether the seed chooses it.
				files, err := generate(1, 1, append(slices.Clone(templates), bad))
				if err == nil || files != nil || !strings.Contains(err.Error(), "template 5 refused") || strings.Contains(err.Error(), text) {
					t.Errorf("part %d: files %v, error %v", i, files, err)
				}
			}
		})
	}
	// A file name directly behind a new line is still the file name.
	if _, err := generate(1, 1, []template{{"{file}", "Run this:\n{file} > out", templates[0].patch}}); err != nil {
		t.Error(err)
	}
	defer func(old []string) { people = old }(people)
	people = []string{"eve" + "@" + "example.com"}
	if _, err := generate(1, 1, templates); err == nil || !strings.Contains(err.Error(), "ticket SYN-1 refused") {
		t.Errorf("an email in the list of people: %v", err)
	}
	defer func(old []template) { templates = old }(templates)
	templates = append(slices.Clone(templates), template{"{file}", "eve" + "@" + "example.com", ""})
	out := filepath.Join(t.TempDir(), "new")
	if err := run(t, "--out", out); err == nil {
		t.Error("the command took a template with an email")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Errorf("a refused template left a folder: %v", err)
	}
}

func TestSyntheticRefusesFolders(t *testing.T) {
	top := t.TempDir()
	for _, dir := range []string{"full", "testdata/in", "Testdata", "empty"} {
		if err := os.MkdirAll(filepath.Join(top, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(top, "full", ".hidden"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"link": "testdata/in", "up": "testdata", "to-full": "full", "nowhere": "missing", "to-empty": "empty", "testdata/out": "../empty"} {
		if err := os.Symlink(to, filepath.Join(top, link)); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{
		"full":           "not empty",
		"to-full":        "not empty",
		"full/.hidden":   "not a directory",
		"testdata":       "testdata",
		"testdata/in":    "testdata",
		"testdata/new":   "testdata",
		"testdata/out":   "testdata",
		"Testdata/new":   "testdata",
		"link":           "testdata",
		"link/new":       "testdata",
		"up/new":         "testdata",
		"nowhere":        "no such file",
		"missing/deeper": "must exist",
	} {
		if err := run(t, "--out", filepath.Join(top, dir)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", dir, err, want)
		}
	}
	for _, c := range []struct{ args, want string }{
		{"--count 0", "1 to 1000"}, {"--count -1", "1 to 1000"}, {"--count 1001", "1 to 1000"}, {"--seed -1", "-seed"}, {"extra", "extra"}, {"--out=", "usage"},
	} {
		out := filepath.Join(top, "never")
		if err := run(t, append([]string{"--out", out}, strings.Fields(c.args)...)...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.args, err, c.want)
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			t.Errorf("%s: a refused call left a folder: %v", c.args, err)
		}
	}
	// The control: an empty folder is fine, also through a link, and then it is full.
	if err := run(t, "--count", "1", "--out", filepath.Join(top, "to-empty")); err != nil {
		t.Error(err)
	}
	if err := run(t, "--out", filepath.Join(top, "empty")); err == nil {
		t.Error("a second run wrote into the same folder")
	}
	if got := names(t, filepath.Join(top, "testdata", "in")); len(got) != 0 {
		t.Errorf("something was written into testdata: %v", got)
	}
}
