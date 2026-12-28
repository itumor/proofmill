package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/contract"
)

// Wanted is a plan that waits for a person.
type Wanted struct {
	Job       string        `json:"job"`
	Requester string        `json:"requester"`
	Plan      contract.Plan `json:"plan"`
}

// Hash names exactly this plan of this requester. Any change needs a new approval.
func (w Wanted) Hash() string {
	b, _ := json.Marshal(w)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type wantedDetail struct {
	Hash string `json:"hash"`
	Wanted
}

// Detail is what an "approval.wanted" record holds.
func (w Wanted) Detail() any { return wantedDetail{w.Hash(), w} }

// Answered is the detail of an "approval.answer" record.
type Answered struct {
	Hash    string `json:"hash"`
	Approve bool   `json:"approve"`
	By      string `json:"by"`
}

// Answer looks for the question and for the first answer to it. The first answer is final.
func Answer(recs []audit.Record, hash string) (asked bool, answer *Answered) {
	for _, r := range recs {
		var a Answered
		if json.Unmarshal(r.Detail, &a) != nil || a.Hash != hash {
			continue
		}
		switch r.Action {
		case "approval.wanted":
			asked = true
		case "approval.answer":
			if asked && answer == nil {
				answer = &a
			}
		}
	}
	return asked, answer
}

// Open returns the plans without an answer, oldest first.
func Open(recs []audit.Record) []Wanted {
	var out []Wanted
	for _, r := range recs {
		var w wantedDetail
		if r.Action != "approval.wanted" || json.Unmarshal(r.Detail, &w) != nil {
			continue
		}
		// The hash is computed again, so the page shows what the approval is for.
		if _, a := Answer(recs, w.Hash); a == nil && w.Wanted.Hash() == w.Hash {
			out = append(out, w.Wanted)
		}
	}
	return out
}
