package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// The records of the one scan of the whole history of a repo. They belong to no job.
const (
	HistoryScanned = "history.scanned"
	HistoryFailed  = "history.failed"
)

// mostFindings is how many findings of one repo a page or a list names. The number counts all of them.
const mostFindings = 50

// OldSecret is a place in the history of a repo where gitleaks finds a secret. It never holds the value.
type OldSecret struct {
	Rule   string `json:"rule"`
	File   string `json:"file"` // or what it is instead, such as "the commit message"
	Commit string `json:"commit"`
}

// History is what the scan of one repo said last.
type History struct {
	Repo     string      `json:"repo"`
	Where    string      `json:"where"` // as in the ledger, because a repo name can stand for two repos
	Count    int         `json:"count"`
	Findings []OldSecret `json:"findings,omitempty"` // at most those that NewHistory keeps
	Reason   string      `json:"reason,omitempty"`   // why there was no scan yet
}

// NewHistory is the record of a scan.
func NewHistory(repo, where string, all []OldSecret) History {
	return History{Repo: repo, Where: where, Count: len(all), Findings: all[:min(len(all), mostFindings)]}
}

// More is how many findings are not named.
func (h History) More() int { return h.Count - len(h.Findings) }

// Lines says it for a terminal, and nothing for a repo without a finding.
func (h History) Lines() (out []string) {
	repo := harmless(h.Repo)
	if h.Reason != "" {
		return []string{fmt.Sprintf("the history of %s was not scanned for secrets yet, and the next run tries again: %s", repo, h.Reason)}
	}
	if h.Count == 0 {
		return nil
	}
	out = []string{fmt.Sprintf("gitleaks finds secrets in the history of %s: %d. They stop no new change. A person has to revoke them.", repo, h.Count)}
	for _, f := range h.Findings {
		out = append(out, fmt.Sprintf("history of %s: rule %s in %s, commit %s", repo, harmless(f.Rule), harmless(f.File), harmless(f.Commit)))
	}
	if n := h.More(); n > 0 {
		out = append(out, fmt.Sprintf("history of %s: %d more", repo, n))
	}
	return out
}

// Scanned returns what the log says about the repo at an address, or nil when nobody tried to scan it.
func Scanned(recs []audit.Record, where string) *History {
	for _, r := range slices.Backward(recs) {
		if h, ok := historyOf(r); ok && h.Where == where {
			return &h
		}
	}
	return nil
}

func historyOf(r audit.Record) (h History, ok bool) {
	if r.Action != HistoryScanned && r.Action != HistoryFailed || json.Unmarshal(r.Detail, &h) != nil {
		return h, false
	}
	return h, h.Repo != ""
}

// Histories returns the last scan of each repo that a project of c still has, sorted by name.
func Histories(recs []audit.Record, c *config.Config) (out []History) {
	seen := map[string]bool{}
	for _, r := range slices.Backward(recs) {
		h, ok := historyOf(r)
		if !ok || seen[h.Where] || !slices.ContainsFunc(c.Routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, h.Repo) }) {
			continue
		}
		seen[h.Where] = true
		out = append(out, h)
	}
	slices.SortStableFunc(out, func(a, b History) int { return strings.Compare(a.Repo, b.Repo) })
	return out
}
