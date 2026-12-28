package checks

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
)

// The printed settings, put into the config, have to name the same images without a digest.
func TestPackSettings(t *testing.T) {
	say := func(c *config.Config, what string) string {
		old := os.Stdout
		defer func() { os.Stdout = old }()
		r, w, _ := os.Pipe()
		os.Stdout = w
		err := packsCommand(t.Context(), command.Env{Config: c}, []string{what})
		w.Close()
		out, _ := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	load := func(more string) *config.Config {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		os.WriteFile(file, []byte(`version: 1
connections: { f: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_X" } }
routes: [{ from: { connection: f }, to: { connection: f, repos: [a/b] }, pack: [go, helm] }]
`+more), 0o600)
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := load("")
	before := say(c, "images")
	if !strings.Contains(before, "@sha256:") {
		t.Fatal("control: no digest in", before)
	}
	var want []string
	for _, l := range strings.Fields(before) {
		name, _, _ := strings.Cut(l, "@")
		want = append(want, name)
	}
	if after := strings.Fields(say(load(say(c, "settings")), "images")); strings.Join(after, " ") != strings.Join(want, " ") {
		t.Errorf("%v, want %v", after, want)
	}
}
