package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/internal/domain"
)

// steps returns the saved steps on disk.
func (p *plant) steps(t *testing.T) []string {
	t.Helper()
	out, err := filepath.Glob(filepath.Join(p.dir, "route", "tickets", "*.outbox", "step.json"))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// resumed returns the details of the records resume.
func (p *plant) resumed(t *testing.T) (out []string) {
	t.Helper()
	records, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Action == "resume" {
			out = append(out, string(r.Detail))
		}
	}
	return out
}

// killed is a plant whose first run was killed in run number at of the writer. The ones before it failed.
func killed(t *testing.T, at int) *plant {
	t.Helper()
	p := &plant{build: step{n: 1000, err: errors.New("broke")}, killAt: at}
	p.start(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var during []byte
	p.kill = func() {
		if s := p.steps(t); len(s) == 1 {
			during, _ = os.ReadFile(s[0]) // a real kill leaves what is there now
		}
		cancel()
	}
	if r := p.run(ctx, t); r.State != "failed" || len(p.fed) != at || len(p.tries(t)) != at-1 {
		t.Fatalf("the first run: %s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
	}
	left := p.steps(t)
	if len(left) != 1 {
		t.Fatal("the killed run left", left)
	}
	if after, err := os.ReadFile(left[0]); err != nil || len(during) == 0 || string(after) != string(during) {
		t.Fatalf("saved before the kill %q, after it %q, %v", during, after, err)
	}
	p.fed, p.killAt = nil, 0
	return p
}

func TestAKilledWriterKeepsItsTries(t *testing.T) {
	p := killed(t, 2) // in the writer of try 1
	r := p.run(t.Context(), t)
	got := p.tries(t)
	if r.State != "failed" || len(got) != 3 || got[1].Try != 2 || got[2].Try != 3 || !strings.Contains(r.Reason, "3 of 3") {
		t.Errorf("%s: %s, %+v", r.State, r.Reason, got)
	}
	if len(p.fed) != 3 { // the restart takes no try, and then the two that are left
		t.Errorf("%d runs of the writer", len(p.fed))
	}
	if got := p.resumed(t); len(got) != 1 || !strings.Contains(got[0], `"step":"build"`) || !strings.Contains(got[0], `"tries":1`) {
		t.Error("resume:", got)
	}

	// The work that is finished after a restart knows the tries as well.
	p = killed(t, 3)
	p.build, p.ci = step{}, []string{"failed"}
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 2 || !strings.Contains(r.Reason, "3 of 3") {
		t.Errorf("the CI after a restart: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// A kill before the first try is known as well.
	p = killed(t, 1)
	p.build = step{}
	if r := p.run(t.Context(), t); r.State != "opened" || len(p.resumed(t)) != 1 || len(p.tries(t)) != 0 {
		t.Errorf("without a try: %s: %s, %v", r.State, r.Reason, p.resumed(t))
	}

	// Control: other settings make another job, with new tries.
	p = killed(t, 2)
	p.cfg.Limits = config.Limits{"repair_rounds": 2}
	p.run(t.Context(), t)
	if got := p.tries(t); len(got) != 3 || got[1].Try != 1 || len(p.resumed(t)) != 0 {
		t.Errorf("other settings: %+v, %v", got, p.resumed(t))
	}
}

// A look that only finds no room is not a run of the job.
func TestAWaitKeepsTheStep(t *testing.T) {
	p := killed(t, 2)
	for range 2 {
		router := p.router(t)
		router.counted, router.taken = true, 1000
		j := router.job("T-1")
		j.ticket, _, _ = p.Ticket(t.Context(), domain.Issue{})
		j.work(t.Context(), nil, func(ctx context.Context) (string, error) { return j.run(ctx, nil) })
		if j.res.State != "waiting" || len(p.steps(t)) != 1 || len(p.resumed(t)) != 0 {
			t.Fatalf("%s: %s, %v, %v", j.res.State, j.res.Reason, p.steps(t), p.resumed(t))
		}
	}
	p.run(t.Context(), t)
	if got := p.tries(t); len(got) != 3 || got[1].Try != 2 {
		t.Errorf("%+v", got)
	}
}

func TestAnUnreadableStepStartsNoWriter(t *testing.T) {
	for name, text := range map[string]string{"cut off": `{"print":"a","st`, "empty": "", "null": "null", "no tries": `{"print":"a","step":"build"}`,
		"negative": `{"print":"a","step":"build","tries":-1}`, "unknown step": `{"print":"a","step":"dance","tries":1}`, "no print": `{"step":"build","tries":1}`} {
		p := killed(t, 2)
		file := p.steps(t)[0]
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		for range 4 { // more often than a worker may fail
			if r := p.run(t.Context(), t); r.State != "failed" || !strings.Contains(r.Reason, file) || len(p.fed) != 0 {
				t.Errorf("%s: %s: %s, %d runs of the writer", name, r.State, r.Reason, len(p.fed))
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != text {
				t.Errorf("%s: the file is now %q, %v", name, b, err)
			}
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		p.build = step{}
		if r := p.run(t.Context(), t); r.State != "opened" {
			t.Errorf("%s: after a person removed it: %s: %s", name, r.State, r.Reason)
		}
	}
}

func TestTheSavedStepHoldsNoSecret(t *testing.T) {
	p := &plant{}
	p.start(t)
	r := p.router(t)
	j := r.job("T-1")
	j.ticket.Key, j.print, j.tries = "T-1", "hush-hush", 1
	if err := j.saveStep(t.Context()); err == nil || strings.Contains(err.Error(), "hush") {
		t.Error("a secret was saved, or the error shows it:", err)
	}
	if s := p.steps(t); len(s) != 0 {
		t.Error("on disk:", s)
	}
	j.print = "abc" // the control
	if err := j.saveStep(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p.steps(t)[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil || len(fields) != 3 || fields["print"] != "abc" || fields["step"] != "build" || fields["tries"] != 1.0 {
		t.Errorf("%s, %v", b, err)
	}
}

func TestAFinishedRunLeavesNoStep(t *testing.T) {
	for want, p := range map[string]*plant{"opened": {}, "refused": {refused: "bad"}, "failed": {build: step{n: 1000, err: errors.New("broke")}}} {
		p.start(t)
		if r := p.run(t.Context(), t); r.State != want || len(p.fed) == 0 {
			t.Fatalf("want %s: %s: %s", want, r.State, r.Reason)
		}
		if s := p.steps(t); len(s) != 0 {
			t.Errorf("%s left %v", want, s)
		}
		if want != "failed" {
			continue
		}
		p.run(t.Context(), t)
		if got := p.tries(t); len(got) != 6 || got[3].Try != 1 || len(p.resumed(t)) != 0 {
			t.Errorf("the next run has no fresh tries: %+v, %v", got, p.resumed(t))
		}
	}
}
