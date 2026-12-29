package learn

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// needed is what unlocks auto: so many right shadow decisions in a row, and one practised revert.
const needed = 20

// notePlan is the plan of one job. Each job writes its own document, so no two requests conflict,
// and a document is a file that a machine may merge.
func notePlan(n int) string {
	return fmt.Sprintf("Write note %[1]d.\n\nproofmill-plan:\n  scope: Add a note\n  files: [notes/n%[1]d.md]\n  risk_class: docs\n"+
		"  acceptance_checks:\n    - { name: the note is there, command: grep -q done notes/n%[1]d.md }\n  expected_result: the note is there\n", n)
}

const noteWorker = `f=$(grep -o 'notes/n[0-9]*\.md' ../job/plan.json | head -n 1); mkdir -p notes; echo done > "$f"`

type trust struct {
	Class     string
	Right     int  `json:"right_in_a_row"`
	Practised bool `json:"practised_revert"`
	Unlocked  bool `json:"auto_unlocked"`
}

// sweep runs `autonomy` and returns what it did and the state that it prints.
func (j *job) sweep(t *testing.T) (string, []trust) {
	t.Helper()
	out := j.must(t, "autonomy")
	var state []trust
	for _, l := range strings.Split(out, "\n") {
		var x trust
		if json.Unmarshal([]byte(l), &x) == nil && x.Class != "" {
			state = append(state, x)
		}
	}
	return out, state
}

// request reads one request by its address. The list of all requests has only one page.
func (s *server) request(t *testing.T, repo, address string) pull {
	t.Helper()
	n, err := strconv.Atoi(address[strings.LastIndex(address, "/")+1:])
	if err != nil {
		t.Fatal(address)
	}
	var p pull
	if c := s.api(t, "GET", fmt.Sprintf("/repos/%s/pulls/%d", repo, n), nil, &p); c != 200 {
		t.Fatal("pull:", c)
	}
	return p
}

// ciSays is the CI of the forge.
func (s *server) ciSays(t *testing.T, repo, commit, state string) {
	t.Helper()
	if c := s.api(t, "POST", "/repos/"+repo+"/statuses/"+commit, map[string]string{"state": state, "context": "main"}, nil); c != 201 {
		t.Fatal("status:", c)
	}
}

// nextNote makes one more issue, runs its job and lets the CI of its request pass.
func (j *job) nextNote(t *testing.T, repo string, n int) (string, pull) {
	t.Helper()
	// By now the factory has added its own label too.
	var labels []struct {
		ID   int
		Name string
	}
	j.s.api(t, "GET", "/repos/"+repo+"/labels", nil, &labels)
	label := 0
	for _, l := range labels {
		if l.Name == "factory" {
			label = l.ID
		}
	}
	if label == 0 {
		t.Fatal("no label:", labels)
	}
	if c := j.s.api(t, "POST", "/repos/"+repo+"/issues", map[string]any{"title": "another note", "body": notePlan(n), "labels": []int{label}}, nil); c != 201 {
		t.Fatal("issue:", c)
	}
	got := j.outcomes(t)
	for key, r := range got {
		if r.State == "opened" && len(r.Requests) == 1 {
			p := j.s.request(t, repo, r.Requests[0])
			if p.Merged || p.State != "open" {
				t.Fatalf("a run merged: %+v", p)
			}
			j.s.ciSays(t, repo, p.Head.SHA, "success")
			return key, p
		}
	}
	t.Fatalf("no new request: %+v", got)
	return "", pull{}
}

func TestARevertLocksAutonomyAgain(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "auto", nil)
	j := newJob(t, []string{repo}, ticket, noteWorker, "",
		after(repo, "{ kind: pipeline, ref: main }")+"limits: { repair_rounds: 0, open_requests: 100, parallel: 6 }\n")
	config := readFile(t, j.dir+"/factory.yaml")
	auto := strings.Replace(config, `    engine: "builtin"`+"\n", `    engine: "builtin"`+"\n    autonomy: auto\n", 1)
	if auto == config {
		t.Fatal("the config has no route to change")
	}
	write(t, j.dir+"/factory.yaml", auto)
	var bodies []string
	for n := range needed {
		bodies = append(bodies, notePlan(n+1))
	}
	numbered(t, j, repo, bodies...)

	got := j.outcomes(t)
	p := s.pulls(t, repo)
	if len(got) != needed || len(p) != needed {
		t.Fatalf("%d jobs and %d requests: %+v", len(got), len(p), got)
	}
	for _, x := range p {
		s.ciSays(t, repo, x.Head.SHA, "success")
	}
	first := ""
	for key, r := range got {
		if slices.Contains(r.Requests, p[0].URL) {
			first = key
		}
	}
	if first == "" {
		t.Fatalf("no job of %s: %+v", p[0].URL, got)
	}

	// The factory only predicts, and a person merges.
	out, _ := j.sweep(t)
	if n := strings.Count(out, "would merge: true"); n != needed {
		t.Fatalf("%d predictions:\n%s", n, out)
	}
	for _, x := range s.pulls(t, repo) {
		if x.Merged {
			t.Fatal("merged before the class earned it:", x.URL)
		}
	}
	for _, x := range p {
		s.merge(t, repo, x, "merge")
	}
	out, state := j.sweep(t)
	if len(state) != 1 || state[0] != (trust{Class: "docs", Right: needed}) {
		t.Fatalf("20 right decisions and no practice:\n%s", out)
	}

	// One planned exercise. It needs no merge of the revert.
	j.must(t, "undo", "--practised", first)

	// Control: the next job of the class is merged alone.
	key, alone := j.nextNote(t, repo, needed+1)
	out, state = j.sweep(t)
	alone = s.request(t, repo, alone.URL)
	if !alone.Merged || s.file(t, repo, fmt.Sprintf("notes/n%d.md", needed+1), "main") == "" {
		t.Fatalf("not merged alone: %+v\n%s", alone, out)
	}
	if len(state) != 1 || state[0] != (trust{Class: "docs", Right: needed, Practised: true, Unlocked: true}) {
		t.Errorf("the state:\n%s", out)
	}

	// The pipeline of main fails on that merge while the policy allows no new work. Nobody may draft
	// the revert now, but the class has lost its trust.
	s.ciSays(t, repo, alone.MergeID, "failure")
	write(t, j.dir+"/freeze.sh", `grep -q '"action":"start"' && a=false || a=true; echo '{"output":{"allow":'$a',"policy_version":"1","reason":"freeze"}}'`)
	now := readFile(t, j.dir+"/factory.yaml")
	write(t, j.dir+"/factory.yaml", strings.Replace(now, "features:\n", "features:\n  gates: { on: true, provider: 'exec:sh ./freeze.sh' }\n", 1))
	j.refused(t, "refused: freeze", "after-merge", key)
	if out, state = j.sweep(t); len(state) != 1 || state[0].Unlocked {
		t.Errorf("a freeze keeps the class unlocked:\n%s", out)
	}
	write(t, j.dir+"/factory.yaml", now)

	// Without the freeze the factory drafts the revert.
	out = j.must(t, "after-merge", key)
	var reverted []pull
	for _, l := range strings.Split(out, "\n") {
		var seen struct {
			State   string
			Reverts []struct{ URL string }
		}
		if json.Unmarshal([]byte(l), &seen) == nil && seen.State == "broken" {
			for _, r := range seen.Reverts {
				reverted = append(reverted, s.request(t, repo, r.URL))
			}
		}
	}
	if len(reverted) != 1 || !reverted[0].Draft || reverted[0].Merged || !strings.Contains(reverted[0].Body, key) {
		t.Fatalf("want a draft revert: %+v\n%s", reverted, out)
	}

	// The same kind of job, with the same config and the same green CI, now waits for a person.
	_, held := j.nextNote(t, repo, needed+2)
	before := s.branches(t, repo)["main"]
	out, state = j.sweep(t)
	held = s.request(t, repo, held.URL)
	if held.Merged || held.State != "open" || s.branches(t, repo)["main"] != before {
		t.Fatalf("merged alone after a revert: %+v\n%s", held, out)
	}
	if len(state) != 1 || state[0] != (trust{Class: "docs", Practised: true}) {
		t.Errorf("the class is not shown as locked:\n%s", out)
	}
}
