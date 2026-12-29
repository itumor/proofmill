package forge

import (
	"testing"
	"time"
)

// What the panel shows of a request: conflict, merged when and by whom, closed.
func TestStateOfAMerge(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const when = "2026-12-01T10:00:00Z"
	gitea := func(pull m) (string, string, m) {
		pull["number"], pull["head"] = 1, m{"sha": shaA}
		return "gitea", "o/a", m{"GET " + pullPath: pull, "GET " + pullPath + "/reviews": []m{}, "GET /repos/o/a/assignees": []m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{}}
	}
	github := func(pull m) (string, string, m) {
		pull["number"], pull["head"] = 1, m{"sha": shaA}
		return "github", "o/a", m{"GET " + pullPath: pull, "GET " + pullPath + "/reviews": []m{}, "GET /repos/o/a/commits/" + shaA + "/check-runs": m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{}}
	}
	gitlab := func(mr m) (string, string, m) {
		return "gitlab", "g/sub/p", m{"GET " + mrPath: gitlabMR(mr), "GET " + mrPath + "/approvals": m{}}
	}
	type want struct {
		state    string
		conflict bool
		at       time.Time
		by       string
	}
	for name, c := range map[string]struct {
		make func(m) (string, string, m)
		pull m
		want want
	}{
		"gitea open":             {gitea, m{"state": "open", "mergeable": true}, want{state: "open"}},
		"gitea conflict":         {gitea, m{"state": "open", "mergeable": false}, want{state: "open", conflict: true}},
		"gitea draft":            {gitea, m{"state": "open", "mergeable": false, "draft": true}, want{state: "open"}},
		"gitea merged":           {gitea, m{"state": "closed", "merged": true, "merged_at": when, "merged_by": m{"login": "ann", "email": "ann@example.com"}}, want{"merged", false, at, "ann"}},
		"gitea closed":           {gitea, m{"state": "closed", "mergeable": false}, want{state: "closed"}},
		"github open":            {github, m{"state": "open", "mergeable": true}, want{state: "open"}},
		"github still compares":  {github, m{"state": "open", "mergeable": nil}, want{state: "open"}},
		"github conflict":        {github, m{"state": "open", "mergeable": false}, want{state: "open", conflict: true}},
		"github merged":          {github, m{"state": "closed", "merged_at": when, "merged_by": m{"login": "ann"}}, want{"merged", false, at, "ann"}},
		"github closed":          {github, m{"state": "closed", "mergeable": false}, want{state: "closed"}},
		"gitlab open":            {gitlab, nil, want{state: "open"}},
		"gitlab conflict":        {gitlab, m{"has_conflicts": true}, want{state: "open", conflict: true}},
		"gitlab merged":          {gitlab, m{"state": "merged", "merged_at": when, "merge_user": m{"username": "ann"}}, want{"merged", false, at, "ann"}},
		"gitlab closed":          {gitlab, m{"state": "closed", "has_conflicts": true}, want{state: "closed"}},
		"an address is no login": {gitlab, m{"state": "merged", "merged_at": when, "merge_user": m{"username": "ann@example.com"}}, want{"merged", false, at, ""}},
	} {
		typ, repo, a := c.make(c.pull)
		s, err := answers(t, typ, a).State(t.Context(), repo, "1")
		if got := (want{s.State, s.Conflict, s.MergedAt, s.MergedBy}); err != nil || got != c.want {
			t.Errorf("%s: %+v, want %+v: %v", name, got, c.want, err)
		}
	}
}

// Gitea calls a request not mergeable while it still compares the branches.
func TestAConflictIsAskedTwice(t *testing.T) {
	calls := 0
	f := answers(t, "gitea", m{"GET " + pullPath: func(m) (int, any) {
		calls++
		return 200, m{"number": 1, "state": "open", "head": m{"sha": shaA}, "mergeable": calls > 1}
	}, "GET " + pullPath + "/reviews": []m{}, "GET /repos/o/a/assignees": []m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{}})
	if s, err := f.State(t.Context(), "o/a", "1"); err != nil || s.Conflict || calls != 2 {
		t.Error(s, err, calls)
	}
}

// Whether a request is merged is known also when its CI cannot be read.
func TestStateWithoutTheRightToReadChecks(t *testing.T) {
	f := answers(t, "gitea", m{"GET " + pullPath: m{"number": 1, "state": "closed", "merged": true, "head": m{"sha": shaA}, "merged_by": m{"login": "ann"}}, "GET " + pullPath + "/reviews": []m{}, "GET /repos/o/a/assignees": []m{}})
	s, err := f.State(t.Context(), "o/a", "1")
	if err == nil || s.State != "merged" || s.MergedBy != "ann" || s.Approvals != nil {
		t.Errorf("%+v %v", s, err)
	}
}
