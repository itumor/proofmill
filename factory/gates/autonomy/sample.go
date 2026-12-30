package autonomy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/itumor/proofmill/factory/audit"
)

// Kind is one kind of mistake that a person can find in a change after its merge.
type Kind struct{ Name, Text string }

// Kinds lists all of them, in the order in which they are shown.
var Kinds = []Kind{
	{"wrong_result", "it does something wrong"},
	{"incomplete", "a part of the ticket is missing"},
	{"too_much", "it changes more than the ticket asked for"},
	{"broke_other", "it broke something that worked before"},
	{"security", "it opens a security hole"},
	{"weak_test", "its tests prove nothing"},
	{"other", "another mistake"},
}

// The answers of a person who looked at a sample.
const (
	Right = "right"
	Wrong = "wrong"
)

// Judged is the record "sample.judged".
type Judged struct {
	Answer string `json:"answer"`         // Right or Wrong
	Kind   string `json:"kind,omitempty"` // only with Wrong
}

// ErrAnswer says that an answer is none of those that a sample can get.
var ErrAnswer = errors.New("the answer must be right, or wrong with one kind of mistake from the list")

// Judge records what a person found in a job that was picked after its merge. Each job gets one answer. The
// caller holds a lock from reading recs to the end of this call.
func Judge(recs []audit.Record, record Record, job string, a Judged) error {
	known := slices.ContainsFunc(Kinds, func(k Kind) bool { return k.Name == a.Kind })
	if !(a.Answer == Right && a.Kind == "" || a.Answer == Wrong && known) {
		return ErrAnswer
	}
	picked := false
	for _, r := range recs {
		if r.Job != job {
			continue
		}
		switch r.Action {
		case "sample.picked":
			picked = true
		case "sample.judged":
			return fmt.Errorf("job %s has its answer already", job)
		}
	}
	if !picked {
		return fmt.Errorf("job %s was not picked for a look after the merge", job)
	}
	return record("sample.judged", job, a)
}

// judged reads the record of an answer. Right gives no trust, because the factory made the merge itself.
func (s *State) judged(r audit.Record) {
	var a Judged
	// A change that a person took back has cost the trust already, and an admin may have decided since.
	if json.Unmarshal(r.Detail, &a) == nil && a.Answer == Wrong && !s.taken[r.Job] {
		s.distrust(r, "a person found a mistake in the change of "+r.Job)
	}
}

// distrust is what follows from a merge that was wrong: the class starts again, and a project that merges at
// once does not any more.
func (s *State) distrust(r audit.Record, why string) {
	s.revert(r, false)
	for _, u := range s.Units {
		if u.Job == r.Job && u.Level == "auto_now" {
			s.Off = append(s.Off, Off{Connection: connection(u.Route), Server: u.Server, Repos: []string{u.Repo}, Job: r.Job, Why: why})
		}
	}
}
