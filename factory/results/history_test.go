package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

func TestHistoryOfFindings(t *testing.T) {
	c := &config.Config{Routes: []config.Route{route("Shop", "a/app"), route("Web", "a/web")}}
	var recs []audit.Record
	add := func(action string, h History) {
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, audit.Record{Action: action, Detail: raw})
	}
	old := OldSecret{Rule: "a-rule", File: "x`y`", Commit: "0123456789abcdef"}
	add(HistoryScanned, NewHistory("a/web", "2", nil))
	add(HistoryFailed, History{Repo: "a/app", Where: "1", Reason: "the image is missing"})
	if h := Scanned(recs, "1"); h == nil || h.Reason == "" {
		t.Errorf("%+v", h)
	}
	if lines := Histories(recs, c)[0].Lines(); len(lines) != 1 || !strings.Contains(lines[0], "a/app was not scanned for secrets yet") || !strings.HasSuffix(lines[0], "the image is missing") {
		t.Errorf("%q", lines)
	}
	add(HistoryScanned, NewHistory("a/app", "1", []OldSecret{old}))
	add(HistoryScanned, NewHistory("a/gone", "3", []OldSecret{old}))
	recs = append(recs, audit.Record{Action: HistoryScanned, Detail: []byte("broken")}, audit.Record{Action: "plan", Detail: []byte(`{"repo":"a/app","where":"1"}`)})

	list := Histories(recs, c)
	if len(list) != 2 || list[0].Repo != "a/app" || list[0].Count != 1 || !slices.Equal(list[0].Findings, []OldSecret{old}) || list[1].Repo != "a/web" || list[1].Count != 0 {
		t.Fatalf("%+v", list)
	}
	if lines := list[1].Lines(); len(lines) != 0 {
		t.Errorf("a clean repo: %q", lines)
	}
	lines := strings.Join(list[0].Lines(), "\n")
	for _, want := range []string{"history of a/app: 1.", "They stop no new change", "rule a-rule in x", "commit 0123456789abcdef"} {
		if !strings.Contains(lines, want) {
			t.Errorf("no %q in %s", want, lines)
		}
	}
	if h := Scanned(recs, "4"); h != nil {
		t.Errorf("nobody scanned it: %+v", h)
	}

	var many []OldSecret
	for i := range mostFindings + 3 {
		many = append(many, OldSecret{Rule: "r", File: fmt.Sprint(i), Commit: "c"})
	}
	h := NewHistory("a/app", "1", many)
	if got := h.Lines(); h.Count != mostFindings+3 || h.More() != 3 || len(got) != mostFindings+2 || !strings.HasSuffix(got[len(got)-1], ": 3 more") {
		t.Errorf("%d, %d more, %d lines", h.Count, h.More(), len(got))
	}
}
