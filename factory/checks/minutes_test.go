package checks

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func TestTheMinutesOfACheck(t *testing.T) {
	for limits, want := range map[*map[string]float64]int{{}: 660, {"check_minutes": 45}: 2760} {
		r, err := newRunner(ports.Env{Config: &config.Config{Limits: *limits}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.limits.TimeoutS != want {
			t.Errorf("%v: %d seconds, want %d", *limits, r.limits.TimeoutS, want)
		}
	}
}
