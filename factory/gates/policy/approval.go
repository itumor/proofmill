package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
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

// Open returns the plans without an answer, oldest first. A plan for the same ticket and repo that
// was asked about later takes the place of an earlier one, whose approval would do nothing.
func Open(recs []audit.Record) []Wanted {
	var out []Wanted
	for _, r := range recs {
		var w wantedDetail
		if r.Action != "approval.wanted" || json.Unmarshal(r.Detail, &w) != nil {
			continue
		}
		// The hash is computed again, so the page shows what the approval is for.
		if w.Wanted.Hash() != w.Hash {
			continue
		}
		out = slices.DeleteFunc(out, func(old Wanted) bool {
			return old.Job == w.Job && old.URL == w.URL && slices.ContainsFunc(old.Plan.Changes, func(c contract.Change) bool {
				return slices.ContainsFunc(w.Plan.Changes, func(d contract.Change) bool { return c.Repo == d.Repo })
			})
		})
		if _, a := Answer(recs, w.Hash); a == nil {
			out = append(out, w.Wanted)
		}
	}
	return out
}
