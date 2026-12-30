package router

import (
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// A check gets what the checks before it found.
func TestCheckGetsTheEvidenceBefore(t *testing.T) {
	j, u := &job{Router: &Router{}}, &unit{repo: "a/b", evidence: []contract.Evidence{{Name: "planted mistakes"}}}
	if in := j.checkIn(u, ports.Worker{}); len(in.Before) != 1 || in.Before[0].Name != "planted mistakes" {
		t.Errorf("%+v", in.Before)
	}
}
