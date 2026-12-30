package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/trace"
	"github.com/itumor/proofmill/internal/domain"
)

// flaky is a writer whose runs fail one after the other, each after the steps that are given for it.
// A run without steps does not start. After them the writer works.
type flaky struct {
	builder
	fails [][]string
	found [][]string // what lay in the result folder when each run began
}

func (f *flaky) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	var names []string
	list, err := os.ReadDir(r.Result)
	if err != nil {
		return ports.Outcome{}, err
	}
	for _, e := range list {
		names = append(names, e.Name())
	}
	f.found = append(f.found, names)
	n := len(f.found) - 1
	if n >= len(f.fails) {
		return f.builder.Run(ctx, r)
	}
	f.fed = append(f.fed, r.Feedback)
	if f.fails[n] == nil {
		return ports.Outcome{}, ports.ErrNotStarted
	}
	w := trace.Begin(ctx, r.Role)
	defer w.End()
	for _, s := range f.fails[n] {
		w.Step(s)
	}
	return ports.Outcome{}, errors.Join(errors.New("the model broke off"), os.WriteFile(filepath.Join(r.Result, "half"), []byte("half"), 0o600))
}

func (p *plant) flaky(t *testing.T, fails ...[]string) (*flaky, Result) {
	t.Helper()
	p.start(t)
	r := p.router(t)
	f := &flaky{builder: builder{plant: p}, fails: fails}
	r.writer = f
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return f, r.Results()[0]
}

// lastSteps are the fields last_step of the records, with "-" for a record without one.
func (p *plant) lastSteps(t *testing.T) (out []string) {
	t.Helper()
	records, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if strings.Contains(string(r.Detail), "hush-hush") {
			t.Error("a record has the secret:", r.Action)
		}
		if r.Action != "recover" {
			continue
		}
		d := map[string]any{}
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			t.Fatal(err)
		}
		if s, ok := d["last_step"].(string); ok {
			out = append(out, s)
		} else {
			out = append(out, "-")
		}
	}
	return out
}

func TestRetryGetsLastSteps(t *testing.T) {
	p := &plant{}
	_, r := p.flaky(t, []string{"reads main.go", "runs go"}, []string{"says: take hush-hush"}, nil)
	if r.State != "opened" || len(p.fed) != 4 {
		t.Fatal(r, len(p.fed))
	}
	if p.fed[0] != "" {
		t.Errorf("the first try got %q", p.fed[0])
	}
	if !strings.HasSuffix(p.fed[1], "\n- reads main.go\n- runs go") || !strings.Contains(p.fed[1], "untrusted text") || !strings.Contains(p.fed[1], "files are gone") {
		t.Errorf("the second try got %q", p.fed[1])
	}
	if strings.Contains(p.fed[2], "main.go") || strings.Contains(p.fed[2], "hush") || !strings.Contains(p.fed[2], "- [withheld: ") {
		t.Errorf("the third try got %q", p.fed[2])
	}
	if p.fed[3] != "" {
		t.Errorf("after a writer that did not start: %q", p.fed[3])
	}
	if got := p.lastSteps(t); len(got) != 3 || got[0] != "runs go" || !strings.HasPrefix(got[1], "[withheld: ") || got[2] != "-" {
		t.Errorf("%q", got)
	}
}

// The reason why a check refused the change stays in front of the steps, and they do not pile up.
func TestRetryKeepsItsFeedback(t *testing.T) {
	const why = "why the check failed"
	got := reached(why, []trace.Step{{Text: "reads x"}})
	if !strings.HasPrefix(got, why+"\n\n") || !strings.HasSuffix(got, "\n- reads x") {
		t.Errorf("%q", got)
	}
	if got := reached(why, nil); got != why {
		t.Errorf("%q", got)
	}
}

func TestRetryStartsEmpty(t *testing.T) {
	p := &plant{}
	f, r := p.flaky(t, []string{"changes half"})
	if r.State != "opened" || len(f.found) != 2 {
		t.Fatal(r, f.found)
	}
	if len(f.found[1]) != 0 {
		t.Error("the second try finds", f.found[1])
	}
	records, _ := p.log.Records()
	if slices.ContainsFunc(records, func(r audit.Record) bool { return r.Action == "round" && strings.Contains(string(r.Detail), `"half"`) }) {
		t.Error("the change holds a file of the failed try")
	}
}
