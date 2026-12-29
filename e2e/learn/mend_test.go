package learn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type note struct {
	Number int
	Body   string
	State  string
}

func (s *server) issues(t *testing.T, repo string) []note {
	t.Helper()
	var all []note
	if c := s.api(t, "GET", "/repos/"+repo+"/issues?type=issues&state=all", nil, &all); c != 200 {
		t.Fatal("issues:", c)
	}
	slices.SortFunc(all, func(a, b note) int { return a.Number - b.Number })
	return all
}

type fate struct {
	Job, Result, Next, Repair string
	Healing                   bool
}

func (j *job) fates(t *testing.T) map[string]fate {
	t.Helper()
	var all struct{ Jobs []fate }
	out := j.must(t, "results", "--json")
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		t.Fatal(err, out)
	}
	got := map[string]fate{}
	for _, f := range all.Jobs {
		got[f.Job] = f
	}
	return got
}

// keep starts a factory that keeps running. stop ends it and returns what it said.
func (j *job) keep(t *testing.T) (stop func() string) {
	t.Helper()
	c, cancel := j.cmd("run", "--watch", "--every", "1s")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceValue(func() string {
		c.Process.Signal(os.Interrupt)
		c.Wait()
		cancel()
		return out.String()
	})
	t.Cleanup(func() { stop() })
	return stop
}

// A merge of the factory breaks the target branch. The factory writes one ticket, a job repairs the branch, and
// then the first job is good again. Gitea cannot run a check again, so the ticket comes at once.
func TestTheFactoryRepairsTheMainBranch(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "mend", app)
	work := `if grep -q defect times.sh; then sed -i '/defect/d' times.sh; else ` + planted + `; fi`
	j := newJob(t, []string{repo}, ticket, work, "", "  after_merge: { on: true, settle_minutes: 0 }\n  plan: { on: true, provider: \"exec:./planner\" }\n")
	write(t, j.dir+"/planner", strings.ReplaceAll(guessingPlanner, "REPO", repo))
	numbered(t, j, repo, planInIssue)
	config := readFile(t, j.dir+"/factory.yaml")
	write(t, j.dir+"/factory.yaml", strings.Replace(config, "    to: {", "    repair_main: true\n    to: {", 1))
	key := j.name(t)
	p := s.pulls(t, repo)
	if len(p) != 1 {
		t.Fatalf("%+v", p)
	}
	s.ciSays(t, repo, s.branches(t, repo)["main"], "success")
	commit := s.merge(t, repo, p[0], "merge")
	s.ciSays(t, repo, commit, "failure")
	j.must(t, "run")
	if f := j.fates(t)[key]; f.Result != "broke" || f.Next == "" || len(s.issues(t, repo)) != 1 {
		t.Fatalf("a single run writes no ticket: %+v", f)
	}

	os.Remove(j.dir + "/data/asked.json") // as if the last question were long ago
	stop := j.keep(t)
	for limit := time.Now().Add(4 * time.Minute); len(s.pulls(t, repo)) < 2; time.Sleep(time.Second) {
		if time.Now().After(limit) {
			t.Fatalf("no request for the repair:\n%s\n%+v", stop(), s.issues(t, repo))
		}
	}
	stop()
	all := s.issues(t, repo)
	if len(all) != 2 || !strings.Contains(all[1].Body, "after the merge of job "+key+", commit "+commit) || !strings.Contains(all[1].Body, "main: failure") || strings.Contains(all[1].Body, "ran once more") {
		t.Fatalf("%+v", all)
	}
	if f := j.fates(t)[key]; f.Result != "broke" || !f.Healing || f.Next != "" || !strings.HasSuffix(f.Repair, fmt.Sprint("/issues/", all[1].Number)) {
		t.Errorf("under repair: %+v", f)
	}
	p = s.pulls(t, repo)
	i := slices.IndexFunc(p, func(x pull) bool { return !x.Merged })
	if i < 0 {
		t.Fatalf("%+v", p)
	}
	s.ciSays(t, repo, s.merge(t, repo, p[i], "merge"), "success")
	if strings.Contains(s.file(t, repo, "times.sh", "main"), "defect") {
		t.Error("the branch is not repaired")
	}
	j.must(t, "run")
	j.must(t, "run")
	for name, f := range j.fates(t) {
		if f.Result != "good" {
			t.Errorf("%s: %+v", name, f)
		}
	}
	if n := len(s.issues(t, repo)); n != 2 || len(j.fates(t)) != 2 {
		t.Errorf("%d tickets", n)
	}
}
