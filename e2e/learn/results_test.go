package learn

import (
	"encoding/json"
	"strings"
	"testing"
)

// result reads what `proofmill results` says about the one ticket of a job.
func (j *job) result(t *testing.T) (r struct {
	Job, Result, Note, Next, Link, Revert, How string
	After                                      []struct{ State, Reason, Link, Log, Before string }
}) {
	t.Helper()
	var all struct {
		Tickets, Merged, Good int
		Jobs                  []json.RawMessage
	}
	out := j.must(t, "results", "--json")
	if err := json.Unmarshal([]byte(out), &all); err != nil || len(all.Jobs) != 1 || all.Tickets != 1 {
		t.Fatal(err, out)
	}
	if err := json.Unmarshal(all.Jobs[0], &r); err != nil {
		t.Fatal(err, out)
	}
	if merged := r.Result != "waiting"; merged != (all.Merged == 1) || (r.Result == "good") != (all.Good == 1) {
		t.Errorf("the sum does not fit the ticket: %s", out)
	}
	return r
}

// Without any target the factory follows the checks of the merged commit, tells what it saw, and
// leaves the target branch and the requests alone.
func TestTheChecksOfAMergedCommit(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	const quiet = "  after_merge: { on: true, settle_minutes: 0 }\n"
	t.Run("good", func(t *testing.T) {
		t.Parallel()
		repo := s.repo(t, "good", app)
		j := newJob(t, []string{repo}, ticket, fix, "", quiet)
		p := opened(t, j, repo)
		if r := j.result(t); r.Result != "waiting" || r.Link != p.URL || r.How != "first" {
			t.Errorf("%+v", r)
		}
		commit := s.merge(t, repo, p, "merge")
		j.must(t, "run")
		if r := j.result(t); r.Result != "unchecked" || !strings.Contains(r.Note, "still waits") {
			t.Errorf("before the checks: %+v", r)
		}
		s.ciSays(t, repo, commit, "success")
		j.must(t, "run")
		if r := j.result(t); r.Result != "good" || r.Next != "" {
			t.Errorf("%+v", r)
		}
		s.ciSays(t, repo, commit, "failure") // good is the end of the watch
		j.must(t, "run")
		if r := j.result(t); r.Result != "good" || len(s.pulls(t, repo)) != 1 {
			t.Errorf("%+v", r)
		}
	})
	for before, want := range map[string]string{"success": "broke", "failure": "unchecked"} {
		t.Run("broken after "+before, func(t *testing.T) {
			t.Parallel()
			repo := s.repo(t, "bad", app)
			j := newJob(t, []string{repo}, ticket, planted, "", quiet)
			p := opened(t, j, repo)
			s.ciSays(t, repo, s.branches(t, repo)["main"], before)
			commit := s.merge(t, repo, p, "squash")
			s.ciSays(t, repo, commit, "failure")
			main := s.branches(t, repo)["main"]
			j.must(t, "run")
			out := j.must(t, "run")
			r := j.result(t)
			if r.Result != want || len(r.After) != 1 || !strings.Contains(r.After[0].Link, commit) || !strings.Contains(r.After[0].Log, "main: failure") {
				t.Fatalf("%+v", r)
			}
			if n := len(s.pulls(t, repo)); n != 1 || s.branches(t, repo)["main"] != main {
				t.Errorf("nobody asked for a revert: %d requests", n)
			}
			if want == "unchecked" {
				if !strings.Contains(r.Note, "before this merge too") || strings.Contains(out, "needs a person now:") {
					t.Errorf("%+v\n%s", r, out)
				}
				return
			}
			if !strings.Contains(out, "T-1: merged and broke something") || r.After[0].Before != "passed" {
				t.Errorf("%+v\n%s", r, out)
			}
			// A person asks for the revert, and another one merges it.
			j.must(t, "undo", "T-1")
			all := s.pulls(t, repo)
			if r := j.result(t); len(all) != 2 || !all[1].Draft || r.Result != "broke" || r.Revert != all[1].URL {
				t.Fatalf("%+v %+v", r, all)
			}
			s.merge(t, repo, all[1], "merge")
			j.must(t, "run")
			if r := j.result(t); r.Result != "reverted" {
				t.Errorf("%+v", r)
			}
		})
	}
}
