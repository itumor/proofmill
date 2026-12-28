package learn

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// numbered makes the tickets of j real issues of repo. The tracker calls the first one "1", and the
// factory names the job after project and number. A ticket file has one text for both, so it hides
// every place that mixes them up.
func numbered(t *testing.T, j *job, repo string, bodies ...string) {
	t.Helper()
	var label struct{ ID int }
	if c := j.s.api(t, "POST", "/repos/"+repo+"/labels", map[string]string{"name": "factory", "color": "#00ff00"}, &label); c != 201 {
		t.Fatal("label:", c)
	}
	for _, body := range bodies {
		if c := j.s.api(t, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "times.sh gives a wrong result", "body": body, "labels": []int{label.ID}}, nil); c != 201 {
			t.Fatal("issue:", c)
		}
	}
	os.RemoveAll(j.dir + "/tickets")
	config := readFile(t, j.dir+"/factory.yaml")
	now := strings.Replace(config, "{ type: file, path: tickets }", fmt.Sprintf("{ type: gitea, url: %q, token: \"env:PROOFMILL_E2E_GITEA\", path: %s }", j.s.url, repo), 1)
	if now == config {
		t.Fatal("the config has no ticket folder")
	}
	write(t, j.dir+"/factory.yaml", now)
}

const planInIssue = "3 times 4 should be 12.\n\nproofmill-plan:\n  scope: Multiply instead of add\n  files: [times.sh]\n  risk_class: code\n" +
	"  acceptance_checks:\n    - { name: unit test, command: sh test.sh }\n  expected_result: sh test.sh passes\n"

// name runs the factory and returns the name that it gives to its one job.
func (j *job) name(t *testing.T) string {
	t.Helper()
	out := j.must(t, "run")
	for _, l := range strings.Split(out, "\n") {
		var r result
		if json.Unmarshal([]byte(l), &r) == nil && r.Ticket != "" {
			return r.Ticket
		}
	}
	t.Fatal("no result:", out)
	return ""
}

func TestLifeOfANumberedTicket(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo, store := s.repo(t, "life", app), s.repo(t, "lessons", nil)
	before := s.file(t, repo, "times.sh", "main")
	j := newJob(t, []string{repo}, ticket, planted, "", after(repo, "{ kind: pipeline, ref: main }")+"  memory: { on: true, repo: "+store+" }\n")
	numbered(t, j, repo, planInIssue)
	key := j.name(t)
	if key == "1" || !strings.HasSuffix(key, "-1") {
		t.Fatalf("the job is called %q", key)
	}
	p := s.pulls(t, repo)
	if len(p) != 1 {
		t.Fatalf("%+v", p)
	}
	j.must(t, "after-merge")
	commit := s.merge(t, repo, p[0], "merge")

	// Whoever knows only the number of the ticket learns the name of the job.
	j.refused(t, "did you mean "+key, "undo", "1")
	j.refused(t, "did you mean "+key, "after-merge", "1")
	write(t, j.dir+"/lesson.md", "In times.sh use the star, not the plus.\n")
	j.refused(t, "did you mean "+key, "lesson", "propose", "1", repo, "lesson.md")
	if n, m := len(s.pulls(t, repo)), len(s.pulls(t, store)); n != 1 || m != 0 {
		t.Fatalf("a wrong name opened requests: %d and %d", n-1, m)
	}

	// The replay of a lesson holds the ticket that the job had, also when somebody changed it since.
	if c := s.api(t, "PATCH", "/repos/"+repo+"/issues/1", map[string]string{"title": "another title", "body": "another text"}, nil); c != 201 {
		t.Fatal("edit:", c)
	}
	j.must(t, "lesson", "propose", key, repo, "lesson.md")
	l := s.pulls(t, store)
	if len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	var files []struct{ Filename string }
	s.api(t, "GET", fmt.Sprintf("/repos/%s/pulls/%d/files", store, l[0].Number), nil, &files)
	kept := ""
	for _, f := range files {
		if strings.HasSuffix(f.Filename, ".replay.json") {
			kept = s.file(t, store, f.Filename, l[0].Head.Ref)
		}
	}
	if !strings.Contains(kept, "3 times 4 should be 12.") || !strings.Contains(kept, "times.sh gives a wrong result") || !strings.Contains(kept, `"`+key+`"`) {
		t.Errorf("the replay does not hold the ticket of the job: %s", kept)
	}

	// The pipeline of main fails, and the revert carries the name of the job.
	if c := s.api(t, "POST", "/repos/"+repo+"/statuses/"+commit, map[string]string{"state": "failure", "context": "main"}, nil); c != 201 {
		t.Fatal("status:", c)
	}
	out := j.must(t, "after-merge")
	p = s.pulls(t, repo)
	if !strings.Contains(out, `"state":"broken"`) || len(p) != 2 || !p[1].Draft || !strings.Contains(p[1].Body, key) {
		t.Fatalf("%s %+v", out, p)
	}
	s.merge(t, repo, p[1], "merge")
	if s.file(t, repo, "times.sh", "main") != before {
		t.Error("the revert does not bring back the old file")
	}
	j.must(t, "after-merge")
	if n := len(s.pulls(t, repo)); n != 2 {
		t.Errorf("%d requests after the revert", n)
	}
}
