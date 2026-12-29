package router

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/trace"
)

// A job shows its steps while it runs, and keeps the transcript only without a secret of the factory.
func TestAJobLeavesATrace(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_MODEL", "key-of-"+"the-model")
	line := func(text string) string {
		return `{"type":"user","sessionId":"11111111-2222-4333-8444-555555555555","message":{"content":"` + text + `"}}`
	}
	for name, c := range map[string]struct {
		text string
		days float64
		want string
	}{
		"good (control)":          {"Fix it", 14, "transcript.kept"},
		"the secret of the forge": {"take hush-hush", 14, "transcript.dropped"},
		"the key of the model":    {"take key-of-" + "the-model", 14, "transcript.dropped"},
		"switched off":            {"Fix it", 0, ""},
	} {
		p := &plant{cfg: &config.Config{Limits: map[string]float64{"transcript_days": c.days, "usd_per_run": 5, "usd_per_day": 5},
			Models: map[string]config.Model{"writer": {Key: "env:PROOFMILL_TEST_MODEL"}}}}
		var during trace.Live
		p.talk = func(ctx context.Context) {
			w := trace.Begin(ctx, "writer")
			defer w.End()
			during, _ = trace.Now(p.dir, "T-1")
			w.Keep(strings.NewReader(line(c.text)))
		}
		p.start(t)
		if r := p.run(t.Context(), t); r.State != "opened" {
			t.Fatal(name, r)
		}
		if during.Role != "writer" {
			t.Errorf("%s: %+v", name, during)
		}
		if _, ok := trace.Now(p.dir, "T-1"); ok {
			t.Error(name, "the job is over")
		}
		got := ""
		records, _ := p.log.Records()
		for _, r := range records {
			if strings.HasPrefix(r.Action, "transcript.") {
				got += r.Action
			}
			if strings.Contains(string(r.Detail), "hush-hush") {
				t.Error(name, "a record has the secret")
			}
		}
		_, err := os.Stat(filepath.Join(p.dir, "transcripts", "T-1", "writer.jsonl"))
		if got != c.want || (err == nil) != (c.want == "transcript.kept") {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// How long a transcript stays changes no result, so no job runs again for it. The way to the model does.
func TestTranscriptDaysRunNothingAgain(t *testing.T) {
	p := &plant{exit: 1, build: step{n: 9}, cfg: &config.Config{Limits: map[string]float64{"transcript_days": 14, "usd_per_run": 5, "usd_per_day": 5}}}
	p.start(t)
	p.run(t.Context(), t)
	starts := func() (n int) {
		records, _ := p.log.Records()
		for _, r := range records {
			if r.Action == "gate.start" {
				n++
			}
		}
		return n
	}
	if starts() != 1 {
		t.Fatal("control: the job did not start")
	}
	p.cfg.Limits["transcript_days"] = 0
	p.run(t.Context(), t)
	if starts() != 1 {
		t.Error("the failed job runs again for a number of days")
	}
	p.cfg.Limits["usd_per_day"] = 6
	p.run(t.Context(), t)
	if starts() != 2 {
		t.Error("control: another limit does not run it again")
	}
}
