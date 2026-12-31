package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

func TestDoctorBrokenBefore(t *testing.T) {
	data := t.TempDir()
	r := config.Route{Name: "Shop"}
	r.To.Repos = []string{"a/app"}
	c := &config.Config{Dir: data, Routes: []config.Route{r}}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	job := func(key, result string, before ...any) {
		t.Helper()
		for _, x := range []struct {
			action string
			detail any
		}{
			{"plan", map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "a/app"}}}}},
			{"round", map[string]any{"repo": "a/app", "evidence": []any{map[string]any{"name": "go: go test", "result": result}}, "failed_before": before}},
			{"job.opened", nil},
		} {
			if _, err := log.Append("a", x.action, key, x.detail); err != nil {
				t.Fatal(err)
			}
		}
	}
	says := func() (string, string) {
		t.Helper()
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		was := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = was }()
		end := "good"
		if err := doctor(t.Context(), c, data, true); err != nil { // this config has other problems
			end = err.Error()
		}
		text, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(text), end
	}
	const line = "note: Shop: the check go: go test fails without a change since "
	broken := map[string]any{"check": "go: go test", "tests": "TestA"}
	job("a-app-1", "skipped", broken)
	text, before := says()
	if strings.Contains(text, "without a change") {
		t.Errorf("one job is enough:\n%s", text)
	}
	job("a-app-2", "skipped", broken)
	text, after := says()
	if strings.Count(text, line) != 1 || !strings.Contains(text, " UTC. Nothing merges alone until it passes.\n") {
		t.Errorf("two jobs:\n%s", text)
	}
	if before != after {
		t.Errorf("it counts as a problem: %s, and before %s", after, before)
	}
	job("a-app-3", "passed")
	if text, _ = says(); strings.Contains(text, "without a change") {
		t.Errorf("the check passed:\n%s", text)
	}
}
