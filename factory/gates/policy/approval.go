package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// Wanted is a plan that waits for a person. The writer gets the text of the ticket too, so the
// approval is for both.
type Wanted struct {
	Job       string        `json:"job"`
	Requester string        `json:"requester"`
	Editors   []string      `json:"editors"` // null: the tracker does not say
	Title     string        `json:"title,omitempty"`
	Text      string        `json:"text,omitempty"` // the start of a long text
	TextHash  string        `json:"text_sha256,omitempty"`
	URL       string        `json:"url,omitempty"`
	Plan      contract.Plan `json:"plan"`
}

const shown = 8000 // letters of the ticket on the page and in the log

func Want(t contract.Ticket, p contract.Plan) Wanted {
	h := sha256.Sum256([]byte(t.Title + "\x00" + t.Body))
	text := []rune(t.Body)
	if len(text) > shown {
		text = append(text[:shown:shown], []rune("\n[cut: read the rest in the ticket]")...)
	}
	return Wanted{Job: t.Key, Requester: t.Author, Editors: t.Editors, Title: t.Title, Text: string(text), TextHash: hex.EncodeToString(h[:]), URL: t.URL, Plan: p}
}

// MayApprove refuses whoever wrote any part of the ticket.
func (f *File) MayApprove(w Wanted, actor, role string) ports.Decision {
	d := f.Authorize(ports.AuthRequest{Actor: actor, Role: role, Action: "approve", Job: w.Job, Requester: w.Requester, Class: w.Plan.RiskClass})
	for _, e := range w.Editors {
		if d.Allow {
			d = f.Authorize(ports.AuthRequest{Actor: actor, Role: role, Action: "approve", Job: w.Job, Requester: e, Class: w.Plan.RiskClass})
		}
	}
	return d
}

// EditorsUnknown says that this ticket may hold text of anybody who can edit tickets.
func (w Wanted) EditorsUnknown() bool { return w.Editors == nil }

// Hash names exactly this plan of this ticket. Any change needs a new approval.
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

// Answer looks for the question and for the first answer to it. A rejection is final. An approval
// ends when the same question is asked again, because the policy did not accept it any more.
func Answer(recs []audit.Record, hash string) (asked bool, answer *Answered) {
	for _, r := range recs {
		if r.Action != "approval.wanted" && r.Action != "approval.answer" {
			continue
		}
		var a Answered
		if json.Unmarshal(r.Detail, &a) != nil || a.Hash != hash {
			continue
		}
		if r.Action == "approval.wanted" {
			asked = true
			if answer != nil && answer.Approve {
				answer = nil
			}
		} else if asked && answer == nil {
			answer = &a
		}
	}
	return asked, answer
}

// replaces reports whether the factory asks w instead of old: the ticket has another text now, or
// its plan is another one for the same repo. Two routes with the same ticket ask about other repos.
func (w Wanted) replaces(old Wanted) bool {
	return w.Job == old.Job && w.URL == old.URL && (w.TextHash != old.TextHash || slices.ContainsFunc(w.Plan.Changes, func(c contract.Change) bool {
		return slices.ContainsFunc(old.Plan.Changes, func(o contract.Change) bool { return o.Repo == c.Repo })
	}))
}

// Open returns the plans that wait for an answer, oldest first.
func Open(recs []audit.Record) []Wanted {
	type question struct {
		Wanted
		hash string
	}
	var open []question
	for _, r := range recs {
		switch r.Action {
		case "approval.wanted":
			var w wantedDetail
			// The hash is computed again, so the page shows what the approval is for.
			if json.Unmarshal(r.Detail, &w) == nil && w.Wanted.Hash() == w.Hash {
				open = slices.DeleteFunc(open, func(q question) bool { return q.hash == w.Hash || w.replaces(q.Wanted) })
				open = append(open, question{w.Wanted, w.Hash})
			}
		case "approval.answer":
			var a Answered
			if json.Unmarshal(r.Detail, &a) == nil {
				open = slices.DeleteFunc(open, func(q question) bool { return q.hash == a.Hash })
			}
		}
	}
	var out []Wanted
	for _, q := range open {
		out = append(out, q.Wanted)
	}
	return out
}
