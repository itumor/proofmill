package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/results"
)

func TestDoctorShowsHistoryFindings(t *testing.T) {
	data := t.TempDir()
	r := config.Route{Name: "Shop"}
	r.To.Repos = []string{"a/app"}
	c := &config.Config{Dir: data, Routes: []config.Route{r}}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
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
	text, before := says()
	if strings.Contains(text, "history") {
		t.Errorf("without a scan:\n%s", text)
	}
	h := results.NewHistory("a/app", "1", []results.OldSecret{{Rule: "a-rule", File: "old", Commit: "0123456789abcdef"}})
	if _, err := log.Append("a", results.HistoryScanned, "", h); err != nil {
		t.Fatal(err)
	}
	text, after := says()
	for _, want := range []string{"note: gitleaks finds secrets in the history of a/app: 1.", "note: history of a/app: rule a-rule in old, commit 0123456789abcdef\n"} {
		if strings.Count(text, want) != 1 {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if before != after {
		t.Errorf("it counts as a problem: %s, and before %s", after, before)
	}
}
