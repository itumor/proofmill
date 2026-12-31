package learn

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// lessonPlanner is scripted, so that a lesson is the only thing that can change its plan. For T-1 it
// guesses wrong unless a lesson says "use the star". For T-2 it is right unless a lesson says
// "print zero".
const lessonPlanner = `#!/bin/sh
in=$(cat)
case "$1" in
start)
  key=T-1 how=guess
  case "$in" in *'"key":"T-2"'*) key=T-2 ;; esac
  case "$key $in" in
    'T-1 '*'"lessons":['*'use the star'*) how=star ;;
    'T-2 '*'"lessons":['*'print zero'*) how=zero ;;
  esac
  echo "{\"output\":{\"handle\":\"$key.$how\"}}" ;;
status)
  h=$(printf %s "$in" | sed -n 's/.*"handle":"\([^"]*\)".*/\1/p')
  file=times.sh check='sh test.sh'
  case "$h" in T-2*) file=neg.sh check='sh testneg.sh' ;; esac
  echo "{\"output\":{\"state\":\"succeeded\",\"plan\":{\"scope\":\"${h#*.}\",\"risk_class\":\"code\",\"expected_result\":\"works\",
   \"changes\":[{\"repo\":\"REPO\",\"files\":[\"$file\"]}],\"acceptance_checks\":[{\"name\":\"unit test\",\"command\":\"$check\"}]}}}" ;;
*) exit 2 ;;
esac
`

// lessonWorker does what the plan says, right or wrong.
const lessonWorker = `p=../job/plan.json
if grep -q neg.sh $p; then
  if grep -q '"zero"' $p; then echo 'echo 0' > neg.sh; else echo 'echo $((0 - $1))' > neg.sh; fi
elif grep -q '"star"' $p; then sed -i 's/+/*/' times.sh
else sed -i 's/+/-/' times.sh; fi`

func lessonTicket(key string) string {
	return "key: " + key + "\ntitle: repair the script\nbody: It gives a wrong result.\nauthor: sample\nlabels: [factory]\n"
}

type result struct {
	Ticket, State string
	Requests      []string
}

// states runs all tickets with a new history and returns the state of each.
func (j *job) states(t *testing.T, data string) map[string]string {
	t.Helper()
	out, _ := j.run("--data", data, "run")
	got := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		var r result
		if json.Unmarshal([]byte(l), &r) == nil && r.Ticket != "" {
			got[r.Ticket] = r.State
		}
	}
	if len(got) != 2 {
		t.Fatalf("want two results:\n%s", out)
	}
	return got
}

func TestMemoryKeepsTheUsefulLessonAndRemovesTheHarmfulOne(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	files := map[string]string{"neg.sh": "echo $1\n", "testneg.sh": "[ \"$(sh neg.sh 5)\" = -5 ]\n",
		// A lesson in the repo of the code is nobody's reviewed lesson.
		"lessons/x.md": "use the star\n"}
	for k, v := range app {
		files[k] = v
	}
	repo, store := s.repo(t, "code", files), s.repo(t, "lessons", nil)
	j := newJob(t, []string{repo}, lessonTicket("T-1")+"", lessonWorker, "",
		fmt.Sprintf("  request: { on: false }\n  plan: { on: true, provider: 'exec:./plan.sh' }\n  memory: { on: true, repo: %s }\n", store))
	write(t, j.dir+"/tickets/u.yaml", lessonTicket("T-2"))
	write(t, j.dir+"/plan.sh", strings.ReplaceAll(lessonPlanner, "REPO", repo))

	want := func(data, t1, t2, when string) {
		t.Helper()
		got := j.states(t, data)
		if got["T-1"] != t1 || got["T-2"] != t2 {
			t.Fatalf("%s: %v, want T-1 %s and T-2 %s", when, got, t1, t2)
		}
	}
	want("data", "refused", "checked", "without lessons")

	// A writer that knows the star repairs T-1. The replay shows that, and leaves no trace in the factory.
	settings := readFile(t, j.dir+"/factory.yaml")
	write(t, j.dir+"/new.yaml", strings.Replace(settings, "s/+/-/", "s/+/*/", 1))
	log := readFile(t, j.dir+"/data/audit.jsonl")
	shown := j.must(t, "replay", "--with", "new.yaml", "--max-usd", "5", "--out", "bench", "T-1", "T-2")
	for _, line := range []string{"T-1 with the settings of today: failed: ", "T-1 with new.yaml: passed", "T-2 with the settings of today: passed", "T-2 with new.yaml: passed"} {
		if !strings.Contains(shown, line) {
			t.Errorf("no %q in:\n%s", line, shown)
		}
	}
	if out := j.must(t, "results", "compare", "bench/old.json", "bench/new.json"); !strings.Contains(out, "1 of 2 passed") || !strings.Contains(out, "2 of 2 passed") || !strings.Contains(out, "not enough data: 2 tickets") {
		t.Error(out)
	}
	if n := len(s.pulls(t, repo)); n != 0 || readFile(t, j.dir+"/data/audit.jsonl") != log || readFile(t, j.dir+"/factory.yaml") != settings {
		t.Errorf("the replay changed the factory, or opened one of %d requests", n)
	}

	write(t, j.dir+"/useful.md", "In times.sh use the star, not the plus.\n")
	write(t, j.dir+"/harmful.md", "neg.sh must print zero.\n")
	write(t, j.dir+"/secret.md", "Log in with AK"+"IAFAKEFAKEFAKE1234\n")
	j.refused(t, "AWS key", "lesson", "propose", "T-1", repo, "secret.md")
	j.refused(t, "may not start", "--role", "viewer", "lesson", "propose", "T-1", repo, "useful.md")
	if n := len(s.pulls(t, store)); n != 0 {
		t.Fatalf("%d requests from refused proposals", n)
	}
	j.must(t, "lesson", "propose", "T-1", repo, "useful.md")
	j.must(t, "lesson", "propose", "T-2", repo, "harmful.md")
	p := s.pulls(t, store)
	if len(p) != 2 || !p[0].Draft || !p[1].Draft {
		t.Fatalf("want two draft requests: %+v", p)
	}
	want("data2", "refused", "checked", "a lesson that nobody merged has no effect")

	// A person merges both, and the second one is a mistake.
	s.merge(t, store, p[0], "merge")
	s.merge(t, store, p[1], "merge")
	want("data3", "checked", "refused", "with both lessons")

	out := j.must(t, "lesson", "replay", repo)
	judged := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var r struct {
			Lesson, Decision string
			With, Without    []bool
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err, l)
		}
		judged[r.Lesson[strings.LastIndex(r.Lesson, "/")+1:][:3]] = fmt.Sprint(r.Decision, r.With, r.Without)
	}
	if judged["t-1"] != "keep[true true true] [false false false]" || judged["t-2"] != "remove[false false false] [true true true]" {
		t.Errorf("%v", judged)
	}

	// The forge shows one request that removes the harmful lesson and its replay, and no other file.
	p = s.pulls(t, store)
	if len(p) != 3 || !p[2].Draft || !strings.Contains(p[2].Title, "Remove a lesson") {
		t.Fatalf("%+v", p)
	}
	var changed []struct{ Filename, Status string }
	s.api(t, "GET", fmt.Sprintf("/repos/%s/pulls/%d/files", store, p[2].Number), nil, &changed)
	if len(changed) != 2 {
		t.Errorf("%+v", changed)
	}
	for _, c := range changed {
		if c.Status != "deleted" || !strings.HasPrefix(c.Filename, "lessons/"+repo+"/t-2-") {
			t.Errorf("%+v", c)
		}
	}
	j.must(t, "lesson", "replay", repo)
	if n := len(s.pulls(t, store)); n != 3 {
		t.Errorf("%d requests after a second replay", n)
	}
	s.merge(t, store, p[2], "merge")
	want("data4", "checked", "checked", "after the review of the removal")

	// Off means off: the useful lesson is still merged, and it has no effect.
	config := readFile(t, j.dir+"/factory.yaml")
	os.WriteFile(j.dir+"/factory.yaml", []byte(strings.Replace(config, "memory: { on: true", "memory: { on: false", 1)), 0o600)
	want("data5", "refused", "checked", "with memory off")
	j.refused(t, "feature memory is off", "lesson", "replay", repo)
}
