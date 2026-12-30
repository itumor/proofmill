package results

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

// merges writes an audit log with so many merged tickets. The first ones broke, the next one was reverted when
// reverted is set, and the others are healthy.
func merges(t *testing.T, all, broken int, reverted bool) string {
	t.Helper()
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		job := "a-app-" + strconv.Itoa(i+1)
		url := "https://github.com/a/app/pull/" + strconv.Itoa(i+1)
		lines := []string{start, plan, allowed, written, passed,
			`job.opened {"result":{"requests":["` + url + `"]}}`,
			`request.state {"repo":"a/app","url":"` + url + `","state":"merged"}`}
		switch {
		case i < broken:
			lines = append(lines, `after.broken {"repo":"a/app","reason":"the checks failed"}`)
		case i == broken && reverted:
			lines = append(lines, `after.broken {"repo":"a/app","reason":"the checks failed"}`,
				`request.state {"repo":"a/app","url":"`+url+`0","state":"merged","reverts":true}`)
		default:
			lines = append(lines, `after.healthy {"repo":"a/app"}`)
		}
		for _, r := range tape(job, lines...) {
			if _, err := log.Append("test", r.Action, r.Job, r.Detail); err != nil {
				t.Fatal(err)
			}
		}
	}
	if all == 0 {
		if _, err := log.Append("test", "gate.follow_up", "", struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	return data
}

// report runs the registered command and returns what it printed. The audit log must stay as it was.
func report(t *testing.T, data string, args ...string) (string, error) {
	t.Helper()
	before, _ := os.ReadFile(audit.File(data))
	file := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := command.All["results"].Run(t.Context(), command.Env{Config: cfg, Data: data}, args)
	if after, _ := os.ReadFile(audit.File(data)); string(before) != string(after) {
		t.Error("the command changed the audit log")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func TestBudget(t *testing.T) {
	many := merges(t, 20, 2, true) // 3 of 20 broke or were reverted
	for _, c := range []struct {
		data, target string
		want         string
		not          string
	}{
		{many, "0.1", "3 of 20 (15.00 %), over the target of 10 %.", "not over"},
		{many, "0.15", "not over the target of 15 %.", ", over the target"},
		{many, "0.2", "not over the target of 20 %.", ", over the target"},
		{many, "1", "not over the target of 100 %.", ", over the target"},
		{many, "-0", ", over the target of 0 %.", "not over"},
		{many, "0", ", over the target of 0 %.", "not over"},
		{merges(t, 19, 19, false), "0.1", "not enough data. 19 tickets merged, and a comparison with 10 % needs 20.", "the target of"},
		{merges(t, 0, 0, false), "0.1", "not enough data. 0 tickets merged", "the target of"},
	} {
		out, err := report(t, c.data, "--target", c.target)
		if err != nil || !strings.Contains(out, c.want) || strings.Contains(out, c.not) {
			t.Errorf("--target %s: %v, want %q and not %q in:\n%s", c.target, err, c.want, c.not, out)
		}
	}
	if out, err := report(t, many); err != nil || strings.Contains(out, "target of") || strings.Contains(out, "enough data") {
		t.Errorf("without the flag: %v:\n%s", err, out)
	}

	var got struct {
		Budget *Budget `json:"broken_target"`
		Merged int
	}
	out, err := report(t, many, "--json", "--target", "0.1")
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Budget == nil || !got.Budget.Over || got.Budget.Broken != (Part{3, 20}) || got.Merged != 20 {
		t.Errorf("--json: %v: %+v", err, got)
	}
	if out, err := report(t, many, "--json"); err != nil || strings.Contains(out, `"broken_target"`) {
		t.Errorf("--json without the flag: %v", err)
	}
}

func TestBudgetRefuses(t *testing.T) {
	data := merges(t, 1, 0, false)
	for _, target := range []string{"5", "-0.1", "NaN", "5%", ""} {
		if out, err := report(t, data, "--target", target); err == nil || !strings.Contains(err.Error(), "share from 0 to 1") || out != "" {
			t.Errorf("--target %q: %v, printed %q", target, err, out)
		}
	}
}

// A merge that nobody checked may be broken too, so the line says how many there are.
func TestBudgetNamesWhatNobodyChecked(t *testing.T) {
	r := Sum(nil, time.Now(), 30, "")
	r.Merged, r.Counts = 25, []Count{{Good, 20}, {Unchecked, 5}}
	if s := r.budget(0.1, nil, nil).String(); !strings.Contains(s, "not over") || !strings.Contains(s, "5 merged tickets were not checked") {
		t.Error(s)
	}
}

// 0.29 * 100 is 28.999999999999996 for a computer.
func TestBudgetAtTheTarget(t *testing.T) {
	r := Report{Merged: 100, Counts: []Count{{Broke, 29}, {Good, 71}}}
	if r.budget(0.29, nil, nil).Over {
		t.Error("29 of 100 is over 29 %")
	}
	if !r.budget(0.28, nil, nil).Over {
		t.Error("29 of 100 is not over 28 %")
	}
}

// A flaky check or a repair makes a broken merge healthy again. The report calls it good, and the line says it.
func TestBudgetNamesWhatPassedLater(t *testing.T) {
	data := merges(t, 20, 0, false)
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tape("a-app-3", `after.broken {"repo":"a/app"}`, `after.healthy {"repo":"a/app"}`) {
		if _, err := log.Append("test", r.Action, r.Job, r.Detail); err != nil {
			t.Fatal(err)
		}
	}
	for project, want := range map[string]bool{"Shop": true, Unknown: false} {
		out, err := report(t, data, "--target", "0.1", "--project", project)
		if err != nil || strings.Contains(out, "0 of 20 (0.00 %), not over the target of 10 %. 1 more failed after the merge and passed later, so it does not count as broken.") != want {
			t.Errorf("%s: %v:\n%s", project, err, out)
		}
	}
}
