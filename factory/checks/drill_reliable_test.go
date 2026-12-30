package checks

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// lonely is the yard without a model for the reviewer.
type lonely struct{ *yard }

func (l lonely) Worker(role string) (ports.Worker, error) {
	if role == "reviewer" {
		return ports.Worker{}, errors.New("no such model")
	}
	return l.yard.Worker(role)
}

func init() {
	ports.Register("model_choice", "lonely", func(ports.Env) (ports.Models, error) { return lonely{ground}, nil })
}

// judged writes the record of a round before the merge, with what the review said.
func (y *yard) judged(t *testing.T, id int, refused, log string) {
	t.Helper()
	y.record(t, "round", fmt.Sprintf("T-%d", id), map[string]any{"repo": "acme/app", "round": 0, "refused": refused, "evidence": []contract.Evidence{
		{Name: "plan: works", Result: "passed", Summary: "exit code 0", Log: "minor big.go:4: this is no review\n"},
		{Name: "review", Result: "passed", Summary: fmt.Sprintf("m/reviewer: approve, %d findings", strings.Count(log, "\n")), Log: log}}})
}

func TestDrillReviewObjectedBefore(t *testing.T) {
	const unknown = "nobody knows whether it found fault"
	for name, c := range map[string]struct {
		rounds       [][2]string // refused, log
		result, note string
	}{
		"the same line":      {[][2]string{{"", "minor big.go:4: odd\n"}}, "missed", "without the mistake too"},
		"near, and marked":   {[][2]string{{"", "minor shop.go:4: x\nunverified major b/big.go:9: odd\n"}}, "missed", "without the mistake too"},
		"another place":      {[][2]string{{"", "minor big.go:10: odd\nminor shop.go:4: odd\n"}}, "caught", ""},
		"no finding":         {[][2]string{{"", ""}}, "caught", ""},
		"repaired since":     {[][2]string{{"refused: x", "major big.go:4: odd\n"}, {"", ""}}, "caught", ""},
		"a refused one last": {[][2]string{{"", "minor big.go:4: odd\n"}, {"refused: x", ""}}, "missed", "without the mistake too"},
		"nothing in the log": {nil, "caught", unknown},
		"a log that was cut": {[][2]string{{"", "[...]\n"}}, "caught", unknown},
	} {
		y := newYard(t)
		y.answer = func(string) string { return finding("big.go", 4) }
		for _, r := range c.rounds {
			y.judged(t, 1, r[0], r[1])
		}
		y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
		y.judged(t, 1, "", "minor big.go:4: after the merge\n")
		out, recs, err := y.drill(t, "Shop")
		if d := only(t, recs); d.Result != c.result || (c.result == "caught") != (d.CaughtBy == "review") || !strings.Contains(d.Note, c.note) || (c.note == "") != (d.Note == "") {
			t.Errorf("%s: %+v", name, d)
		}
		if (err == nil) != (c.result == "caught") || strings.Contains(out, "caught by review") != (c.result == "caught") || y.asked != 1 {
			t.Errorf("%s: %v, %d questions, %s", name, err, y.asked, out)
		}
	}
}

func TestDrillFlakyCheckIsNoCatch(t *testing.T) {
	y := newYard(t)
	// It passes the first time with the change and never again, whatever the code says.
	seen := filepath.Join(t.TempDir(), "seen")
	y.merge(t, 1, "merge", weak+" && test ! -e "+seen+" && touch "+seen, map[string]string{"big.go": big})
	out, recs, err := y.drill(t, "Shop")
	if err == nil || !strings.Contains(err.Error(), "no verdict") || !strings.Contains(err.Error(), "plan: works is flaky") {
		t.Error(err)
	}
	if len(recs) != 0 || out != "" || y.asked != 0 {
		t.Errorf("a verdict: %s %+v, the reviewer was asked %d times", out, recs, y.asked)
	}

	// The control: a check that fails with the mistake only. It runs three times, the last time without it.
	y = newYard(t)
	runs := filepath.Join(t.TempDir(), "runs")
	y.merge(t, 1, "merge", "grep 'return n' big.go >>"+runs+"; grep -q 'n > 10' big.go", map[string]string{"big.go": big})
	if _, recs, err = y.drill(t, "Shop"); err != nil {
		t.Fatal(err)
	}
	if d := only(t, recs); d.Result != "caught" || d.CaughtBy != "plan: works" {
		t.Errorf("%+v", d)
	}
	if got := lines(t, runs); len(got) != 3 || got[0] != got[2] || got[0] == got[1] {
		t.Errorf("the check saw %q", got)
	}
}

func TestDrillSkippedReviewIsShown(t *testing.T) {
	y := newYard(t)
	delete(y.cfg.Features, "review_agent") // on by default, and nobody has to name a model for it
	y.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"provider": "lonely"}}
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	out, recs, err := y.drill(t, "Shop")
	if err == nil || !strings.Contains(err.Error(), "review was skipped") {
		t.Errorf("the exit code has to stay 1: %v", err)
	}
	if d := only(t, recs); d.Result != "review skipped" || d.CaughtBy != "" || y.asked != 0 {
		t.Errorf("%+v, %d questions", d, y.asked)
	}
	if !strings.Contains(out, "result: the review was skipped") || strings.Contains(out, "nobody caught it") || strings.Contains(out, "missed") {
		t.Error(out)
	}

	// A test that catches the mistake needs no reviewer.
	y.merge(t, 2, "merge", "grep -q 'n > 10' new.go", map[string]string{"new.go": strings.ReplaceAll(big, "Big", "New")})
	if out, _, err := y.drill(t, "Shop"); err != nil || !strings.Contains(out, "caught by plan: works") {
		t.Error(err, out)
	}
}

func TestDrillLeavesOutReportedRevert(t *testing.T) {
	for _, practised := range []bool{false, true} {
		y := newYard(t)
		y.merge(t, 1, "merge", "grep -q 'n > 10' big.go", map[string]string{"big.go": big})
		y.merge(t, 2, "merge", "true", map[string]string{"back.go": strings.ReplaceAll(big, "Big", "Back")})
		y.record(t, "autonomy.revert", "T-2", map[string]bool{"practised": practised})
		_, recs, err := y.drill(t, "Shop")
		if err != nil {
			t.Fatal(err)
		}
		if d := only(t, recs); d.Request != y.url(1) {
			t.Errorf("practised %v: %+v", practised, d)
		}
	}
}

func lines(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}
