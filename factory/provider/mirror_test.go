package provider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
)

// Somebody who writes the whole local log again gets a chain that fits. Only the copy knows better.
func TestTheMirrorSeesAChangedLog(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "copy.sh"), []byte("cat >> copy.txt; echo >> copy.txt; echo '{\"output\":{\"seq\":1,\"hash\":\""+strings.Repeat("a", 64)+"\"}}'\n"), 0o600)
	e := command.Env{Data: dir, Config: &config.Config{Dir: dir, Features: map[string]config.Feature{
		"audit": {On: true, Settings: map[string]any{"on": true, "provider": []any{"builtin", "exec:sh ./copy.sh"}}}}}}
	write := func(jobs ...string) {
		t.Helper()
		log, err := audit.Open(audit.File(dir))
		for _, j := range jobs {
			if err == nil {
				_, err = log.Append("ann", "job.opened", j, nil)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	copied := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "copy.txt"))
		return strings.Count(string(b), "job.opened")
	}
	run := command.All["audit-mirror"].Run
	write("T-1", "T-2")
	if err := run(t.Context(), e, nil); err != nil {
		t.Fatal(err)
	}
	before := copied()
	write("T-3")
	if err := run(t.Context(), e, nil); err != nil || copied() <= before {
		t.Fatalf("control: a longer log is copied on: %v, %d and %d", err, before, copied())
	}
	before = copied()
	os.Remove(audit.File(dir))
	write("T-1", "T-9", "T-3", "T-4")
	if err := run(t.Context(), e, nil); err == nil || !strings.Contains(err.Error(), "the local log was changed") || copied() != before {
		t.Errorf("a new history: %v", err)
	}
}
