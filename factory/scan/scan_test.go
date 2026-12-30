package scan

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/intake"
)

const (
	module = "module example.com/m\n\ngo 1.21\n"
	good   = "package m\n\nfunc F() int { return 1 }\n"
	bad    = "package m\n\nimport \"fmt\"\n\nfunc G() {\n\tfmt.Printf(\"%d\\n\", \"x\")\n}\n"
)

// repo writes a folder. The arguments are names and texts in turn.
func repo(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for f := range slices.Chunk(files, 2) {
		name := filepath.Join(dir, f[0])
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(f[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func try(t *testing.T, dir string, asJSON bool) (string, string) {
	t.Helper()
	var out bytes.Buffer
	if err := scan(t.Context(), &out, dir, asJSON); err != nil {
		return out.String(), err.Error()
	}
	return out.String(), ""
}

func TestParse(t *testing.T) {
	text, err := os.ReadFile("testdata/vet.txt")
	if err != nil {
		t.Fatal(err)
	}
	found, rest := parse("/repo", "tools", string(text))
	want := []finding{
		{"tools/a.go", 6, `fmt.Printf format %d has arg "x" of wrong type string`},
		{"tools/a.go", 16, `fmt.Printf format %d has arg "x" of wrong type string`},
		{"tools/sub/b.go", 7, "L passes lock by value: example.com/m/sub.T contains sync.Mutex"},
	}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("got  %v\nwant %v", found, want)
	}
	starts := []string{"bad/c.go:3:13: cannot use", "/etc/passwd:7: outside", "example.com/m: unusedresult: ", "miss/d.go:3:8: no required module", " go get"}
	if len(rest) != len(starts) {
		t.Fatalf("the lines that are no finding: %q", rest)
	}
	for i, start := range starts {
		if !strings.HasPrefix(rest[i], start) {
			t.Errorf("line %d is %q, not %q", i, rest[i], start)
		}
	}
	for _, cut := range []string{"{\n\t\"a\": {\n", "{\n\tx\n}\n"} {
		if _, rest := parse("/repo", ".", cut); len(rest) != 1 {
			t.Errorf("the broken output %q gave %q", cut, rest)
		}
	}
}

func TestScan(t *testing.T) {
	for name, c := range map[string]struct {
		files    []string
		out, err string // err is a part of the error, "" for none
	}{
		"clean":   {[]string{"go.mod", module, "a.go", good}, "clean, modules checked: 1\n", ""},
		"finding": {[]string{"go.mod", module, "a.go", good, "tools/go.mod", module, "tools/x.go", bad}, "tools/x.go:6: fmt.Printf format %d has arg \"x\" of wrong type string\n", "go vet findings: 1"},
		// The good module must not hide that the other one was not checked.
		"missing module":               {[]string{"go.mod", module, "a.go", good, "b/go.mod", module, "b/x.go", "package m\n\nimport _ \"example.com/none\"\n"}, "", "failed: go vet did not check all of b/go.mod"},
		"go that is too old":           {[]string{"go.mod", "module example.com/m\n\ngo 1.999\n", "a.go", good}, "", "failed: "},
		"broken go.mod":                {[]string{"go.mod", "nonsense\n", "a.go", good}, "", "failed: "},
		"nothing to check":             {[]string{"go.mod", module, "a.go", good, "b/go.mod", module, "b/x_plan9.go", bad}, "", "failed: go vet did not check all of b/go.mod"},
		"a name that lies":             {[]string{"go.mod", module, "a.go", good, "b/go.mod", module, "b/z\nno packages to vet\n.go", bad}, `"b/z\nno packages to vet\n.go"` + ":6: fmt.Printf format %d has arg \"x\" of wrong type string\n", "failed: go vet did not check all of b/go.mod"},
		"does not compile":             {[]string{"go.mod", module, "a.go", good, "b/b.go", "package b\n\nvar x int = \"a\"\n"}, "", "b/b.go:3:"},
		"import that does not compile": {[]string{"go.mod", module, "a/a.go", "package a\n\nvar X int = \"s\"\n", "b/b.go", "package b\n\nimport \"example.com/m/a\"\n\nvar Y = a.X\n", "c/c.go", bad}, "c/c.go:6: fmt.Printf format %d has arg \"x\" of wrong type string\n", "go vet findings: 1\nfailed: go vet did not check all of go.mod"},
		"line comment":                 {[]string{"go.mod", module, "gen.go", strings.Replace(bad, "func", "//line gen.y:100\nfunc", 1)}, "gen.y:101: fmt.Printf format %d has arg \"x\" of wrong type string\n", "go vet findings: 1"},
		"import cycle":                 {[]string{"go.mod", module, "a/a.go", "package a\n\nimport _ \"example.com/m/b\"\n", "b/b.go", "package b\n\nimport _ \"example.com/m/a\"\n"}, "", "import cycle not allowed"},
		"left out":                     {[]string{"go.mod", module + "\nignore ./svc\n", "a.go", good, "svc/x.go", bad}, "clean, modules checked: 1\n", ""},
		"no module":                    {[]string{"a.go", good}, "", "no go.mod"},
	} {
		t.Run(name, func(t *testing.T) {
			out, failed := try(t, repo(t, c.files...), false)
			if out != c.out || !strings.Contains(failed, c.err) || c.err == "" && failed != "" {
				t.Errorf("got %q and the error %q", out, failed)
			}
		})
	}
}

// A run that fails and prints nothing is not clean.
func TestSilentFailure(t *testing.T) {
	root := repo(t, "bin/go", "#!/bin/sh\n[ \"$1\" != env ] || { echo \"$FAKE\"; exit 0; }\nexit 3\n")
	if err := os.Chmod(filepath.Join(root, "bin/go"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE", root)
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	out, failed := try(t, repo(t, "go.mod", module, "a.go", good), false)
	if strings.Contains(out, "clean") || !strings.Contains(failed, "failed") {
		t.Errorf("got %q and the error %q", out, failed)
	}
}

// The command gets the settings of the pack and no other variable of this machine.
func TestEnvironment(t *testing.T) {
	root := repo(t, "bin/go", "#!/bin/sh\n[ \"$1\" != env ] || { echo \"$FAKE\"; exit 0; }\necho \"$*\" > \"$0.log\"\n/usr/bin/env >> \"$0.log\"\n")
	if err := os.Chmod(filepath.Join(root, "bin/go"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE", root)
	t.Setenv("MY_TOKEN", "x")
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	if out, failed := try(t, repo(t, "go.mod", module, "a.go", good), false); failed != "" {
		t.Fatalf("got %q and the error %q", out, failed)
	}
	b, err := os.ReadFile(filepath.Join(root, "bin/go.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if lines[0] != "vet -json ./..." {
		t.Errorf("the command is %q", lines[0])
	}
	for _, want := range []string{"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-buildvcs=false", "CGO_ENABLED=0", "GOWORK=off"} {
		if !slices.Contains(lines, want) {
			t.Errorf("%s is missing in %q", want, lines)
		}
	}
	for _, l := range lines[1:] {
		k, _, _ := strings.Cut(l, "=")
		if !slices.Contains(append([]string{"GOTOOLCHAIN", "GOPROXY", "GOFLAGS", "CGO_ENABLED", "GOWORK", "PWD", "SHLVL", "_", "OLDPWD", "__CF_USER_TEXT_ENCODING"}, kept...), k) {
			t.Errorf("the command got %s", k)
		}
	}
}

// The go in PATH can be a version manager that starts what a file of the current folder names. So it runs
// at the root folder only, and the command gets no variable of this machine that it does not need.
func TestRepoChoosesNoProgram(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	dir := repo(t, "go", "#!/bin/sh\npwd >> \"$LOG\"\necho \"$REAL\"\n")
	if err := os.Chmod(filepath.Join(dir, "go"), 0o700); err != nil {
		t.Fatal(err)
	}
	program, err := tool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOG", log)
	t.Setenv("REAL", filepath.Dir(filepath.Dir(program)))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "-vettool=/nonexistent")
	if out, failed := try(t, repo(t, "go.mod", module, "a.go", good), false); failed != "" {
		t.Errorf("got %q and the error %q", out, failed)
	}
	if b, err := os.ReadFile(log); err != nil || string(b) != "/\n" {
		t.Errorf("the go in PATH ran in %q, %v", b, err)
	}
}

func TestChangesNoFile(t *testing.T) {
	dir := repo(t, "go.mod", module, "a.go", good, "x.go", bad, "go.work", "go 1.21\n\nuse .\n")
	list := func() (out []string) {
		if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			out = append(out, p+"\n"+string(b))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := list()
	try(t, dir, false)
	if after := list(); !slices.Equal(before, after) {
		t.Errorf("before %q\nafter %q", before, after)
	}
}

func TestFindingsAreDrafts(t *testing.T) {
	dir := repo(t, "go.mod", module, "x.go", strings.Replace(bad, "\n}", "\n\tfmt.Printf(\"%d\\n\", \"y\")\n}", 1))
	out, failed := try(t, dir, true)
	tickets, err := intake.Detect([]byte(out), []string{"scan"})
	if err != nil || len(tickets) != 1 || tickets[0].Title != "Repair what go vet finds in x.go" ||
		!strings.Contains(tickets[0].Body, "- line 6: ") || !strings.Contains(tickets[0].Body, "- line 7: ") {
		t.Errorf("got %+v, %v from\n%s", tickets, err, out)
	}
	if failed == "" {
		t.Error("findings gave no error")
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"--fix", "a"}} {
		if err := command.All["scan"].Run(t.Context(), command.Env{}, args); err == nil {
			t.Errorf("%q gave no error", args)
		}
	}
}

// The step of the pack and the one here have to stay the same.
func TestSameStepAsThePack(t *testing.T) {
	b, err := os.ReadFile("../../packs/go/each.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"go vet ./...", "export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-buildvcs=false CGO_ENABLED=0\n"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("packs/go/each.sh has no %q any more, so look at vet in this package too", s)
		}
	}
}
