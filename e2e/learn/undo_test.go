package learn

import (
	"os"
	"strings"
	"testing"
)

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// twoRepos is an external planner whose plan changes one file in each repo.
func twoRepos(a, b string) string {
	return `#!/bin/sh
in=$(cat)
case "$1" in
start) echo '{"output":{"handle":"h"}}' ;;
status) echo '{"output":{"state":"succeeded","plan":{"scope":"Multiply","risk_class":"code","expected_result":"works",
 "changes":[{"repo":"` + a + `","files":["times.sh"]},{"repo":"` + b + `","files":["times.sh"]}],
 "acceptance_checks":[{"name":"unit test","command":"sh test.sh"}]}}}' ;;
*) exit 2 ;;
esac
`
}

func TestUndoRevertsAllReposInReverseOrder(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	first, second := s.repo(t, "first", app), s.repo(t, "second", app)
	unplanned, _, _ := strings.Cut(ticket, "plan:") // a plan in the ticket would win over the planner
	j := newJob(t, []string{first, second}, unplanned, fix, "", "  plan: { on: true, provider: 'exec:./plan.sh' }\n")
	write(t, j.dir+"/plan.sh", twoRepos(first, second))
	out := j.must(t, "run")
	a, b := s.pulls(t, first), s.pulls(t, second)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("%d and %d requests after: %s", len(a), len(b), out)
	}
	// Nothing is merged yet, so there is nothing to undo.
	j.refused(t, "nothing to revert", "undo", "T-1")
	s.merge(t, first, a[0], "squash")
	s.merge(t, second, b[0], "merge")
	was := [2]map[string]string{s.branches(t, first), s.branches(t, second)}

	j.refused(t, "role viewer may not start", "--role", "viewer", "undo", "T-1")
	j.refused(t, "no request in the audit log", "undo", "T-9")
	if len(s.pulls(t, first)) != 1 || len(s.pulls(t, second)) != 1 {
		t.Fatal("a refused undo opened a request")
	}

	j.must(t, "undo", "T-1")
	a, b = s.pulls(t, first), s.pulls(t, second)
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("%+v %+v", a, b)
	}
	if !a[1].Draft || !b[1].Draft {
		t.Error("the reverts must be drafts")
	}
	// The change merged second is reverted first.
	if !strings.HasSuffix(strings.TrimSpace(a[1].Body), "Merge first: "+b[1].URL) || strings.Contains(b[1].Body, "Merge first") {
		t.Errorf("order:\n%s\n---\n%s", a[1].Body, b[1].Body)
	}
	// No existing branch moved, so nothing was forced.
	for i, repo := range []string{first, second} {
		now := s.branches(t, repo)
		for name, sha := range was[i] {
			if now[name] != sha {
				t.Errorf("%s: branch %s moved", repo, name)
			}
		}
		if len(now) != len(was[i])+1 {
			t.Errorf("%s: branches %v", repo, now)
		}
	}
	j.must(t, "undo", "T-1")
	if len(s.pulls(t, first)) != 2 || len(s.pulls(t, second)) != 2 {
		t.Error("a second undo opened more requests")
	}
}

func TestUndoStopsWhenAPersonIsNeeded(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	t.Run("later change on the same line", func(t *testing.T) {
		repo := s.repo(t, "later", app)
		j := newJob(t, []string{repo}, ticket, fix, "", "")
		s.merge(t, repo, opened(t, j, repo), "merge")
		s.commit(t, repo, "times.sh", "#!/bin/sh\necho $(( $2 * $1 ))\n")
		j.refused(t, "a person has to write this revert", "undo", "T-1")
		if len(s.pulls(t, repo)) != 1 || len(s.branches(t, repo)) != 2 {
			t.Error("it left something on the forge")
		}
	})
	t.Run("a revert must not bring back a secret", func(t *testing.T) {
		files := map[string]string{"times.sh": app["times.sh"] + "# AK" + "IAFAKEFAKEFAKE1234\n", "test.sh": app["test.sh"]}
		repo := s.repo(t, "secret", files)
		j := newJob(t, []string{repo}, ticket, fix+`; sed -i '/^# AK/d' times.sh`, "", "")
		s.merge(t, repo, opened(t, j, repo), "merge")
		j.refused(t, "the patch adds a AWS key", "undo", "T-1")
		if len(s.pulls(t, repo)) != 1 || len(s.branches(t, repo)) != 2 {
			t.Error("it left something on the forge")
		}
	})
	t.Run("a branch with other content is not touched", func(t *testing.T) {
		repo := s.repo(t, "taken", app)
		j := newJob(t, []string{repo}, ticket, fix, "", "")
		commit := s.merge(t, repo, opened(t, j, repo), "merge")
		branch := "proofmill/revert-T-1-" + commit[:12]
		if c := s.api(t, "POST", "/repos/"+repo+"/branches", map[string]string{"new_branch_name": branch, "old_ref_name": "main"}, nil); c != 201 {
			t.Fatal(c)
		}
		was := s.branches(t, repo)[branch]
		j.refused(t, "exists with other content", "undo", "T-1")
		if s.branches(t, repo)[branch] != was || len(s.pulls(t, repo)) != 1 {
			t.Error("the branch of someone else moved")
		}
	})
}
