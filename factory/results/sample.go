package results

import (
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// OneIn is how many changes that merged without a person stand behind one that a person looks at afterwards.
const OneIn = 10

// Sample is a job that was picked for a look after its merge.
type Sample struct {
	Answer string `json:"answer,omitempty"` // right or wrong, and empty while it waits for a person
	Kind   string `json:"kind,omitempty"`   // of the mistake, when it was wrong
}

// Picks says whether a job with this name is in the sample. Only the name decides, so the answer is always
// the same and nobody can choose.
func Picks(job string) bool {
	h := sha256.Sum256([]byte(job))
	return binary.BigEndian.Uint64(h[:8])%OneIn == 0
}

// Due returns the jobs that belong to the sample and are not recorded yet: the name is picked, and the
// factory merged every request without a person. What broke or was reverted since counts too, because the
// share would look too good without it.
func Due(recs []audit.Record, c *config.Config, now time.Time) (out []*Job) {
	var mine []audit.Record
	for _, r := range recs { // most jobs are not in the sample, so do not read them
		if Picks(r.Job) {
			mine = append(mine, r)
		}
	}
	for _, j := range Of(mine, c, now) {
		if j.Sample == nil && j.Outcome.Merged() && j.alone() {
			out = append(out, j)
		}
	}
	return out
}

// Unjudged returns the picked jobs that wait for a person, in the order of jobs.
func Unjudged(jobs []*Job) (out []*Job) {
	for _, j := range jobs {
		if j.Sample != nil && j.Sample.Answer == "" {
			out = append(out, j)
		}
	}
	return out
}

// judge takes the first answer. One for a job that was not picked is no sample.
func (j *Job) judge(answer, kind string) {
	if j.Sample != nil && j.Sample.Answer == "" && (answer == "right" || answer == "wrong") {
		j.Sample.Answer, j.Sample.Kind = answer, kind
	}
}
