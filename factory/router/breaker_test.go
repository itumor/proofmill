package router

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

// A refused ticket runs again when the config changed, so the runs of the writer show what counts as a change.
func TestBreakerMakesNoNewWork(t *testing.T) {
	p := &plant{refused: "no", cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 0}}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 1 {
		t.Fatalf("control: %s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
	}
	for _, s := range []map[string]any{{"on": false}, {"on": true, "failed_jobs": 3.0}, {"on": true, "failed_jobs": 4.0}} {
		p.cfg.Features["breaker"] = config.Feature{On: s["on"] == true, Settings: s}
		if p.run(t.Context(), t); len(p.fed) != 1 {
			t.Fatalf("%v: %d runs of the writer", s, len(p.fed))
		}
		if _, set := p.cfg.Features["breaker"]; !set {
			t.Fatal("the block is gone from the config")
		}
	}
	p.cfg.Features["request"] = config.Feature{On: true, Settings: map[string]any{"on": true, "draft": true}}
	if p.run(t.Context(), t); len(p.fed) != 2 {
		t.Errorf("control: another setting makes new work, but the writer ran %d times", len(p.fed))
	}
	// A file whose only feature is the breaker is the same as one without features.
	if got := withoutImpact(map[string]config.Feature{"breaker": {On: true}}); got != nil {
		t.Errorf("%v", got)
	}
}
