package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
)

// Whoever gets the program gets the licence texts of everything in it, in the versions that are in it.
func TestLicences(t *testing.T) {
	b, err := os.ReadFile("../../THIRD_PARTY_LICENSES.txt")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for l := range strings.Lines(string(b)) {
		if name, ok := strings.CutPrefix(l, "================ "); ok {
			have[strings.TrimSpace(name)] = true
		}
	}
	want := map[string]bool{}
	for _, system := range []string{"linux", "darwin"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", "./cmd/sortie")
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "GOOS="+system, "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		for l := range strings.Lines(string(out)) {
			if l = strings.TrimSpace(l); l != "" {
				want[l] = true
			}
		}
	}
	var lock struct {
		Packages map[string]struct {
			Version             string
			Dev, Optional, Peer bool
		}
	}
	if b, err = os.ReadFile("../../web/package-lock.json"); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		t.Fatal(err)
	}
	for p, v := range lock.Packages {
		if p != "" && !v.Dev && !v.Optional && !v.Peer {
			_, name, _ := strings.Cut(path.Clean("/"+p), "node_modules/")
			if i := strings.LastIndex(name, "node_modules/"); i >= 0 {
				name = name[i+len("node_modules/"):]
			}
			want[name+" "+v.Version] = true
		}
	}
	if len(want) < 20 {
		t.Fatalf("only %d modules and packages: the list is broken", len(want))
	}
	for name := range want {
		if !have[name] {
			t.Errorf("THIRD_PARTY_LICENSES.txt has no text for %s: run scripts/licences.sh", name)
		}
	}
}
