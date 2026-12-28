package policy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"

	_ "modernc.org/sqlite" // the orchestrator's database, see Resume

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

// Resume lets jobs run again whose plan got an answer. The orchestrator starts a ticket once and
// counts the run that ended with waiting, so that run is set aside in its history. Call it while
// the orchestrator does not run. db is its database file.
func Resume(ctx context.Context, db string, recs []audit.Record) error {
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	answered := map[string]bool{}
	for _, r := range recs {
		switch {
		case r.Action == "job.waiting":
			answered[r.Job] = false
		case r.Action == "approval.answer":
			if _, waits := answered[r.Job]; waits {
				answered[r.Job] = true
			}
		case strings.HasPrefix(r.Action, "job."):
			delete(answered, r.Job)
		}
	}
	d, err := sql.Open("sqlite", db)
	if err != nil {
		return err
	}
	defer d.Close()
	for job, yes := range answered {
		if !yes {
			continue
		}
		if _, err := d.ExecContext(ctx, `UPDATE run_history SET issue_id = 'waited:' || id || ':' || issue_id
			WHERE identifier = ? AND issue_id NOT LIKE 'waited:%'`, job); err != nil {
			return err
		}
	}
	return nil
}
