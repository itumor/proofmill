package router

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

func TestOneUnusableTestIsLeftOut(t *testing.T) {
	const foreign = "Nobody asked for this."
	e := (&exam{answers: []string{tests(t, foreign, "false", wish, "grep -q new x")}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 passed"}) {
		t.Fatal(got, e.seen)
	}
	if _, log := e.actions(t); len(e.asked) != 1 || !strings.Contains(log, `"written":2`) || !strings.Contains(log, `"left_out":1`) {
		t.Errorf("%d questions, %s", len(e.asked), log)
	}

	// Nothing is usable, not even the second time: no test, and no try is gone.
	e = (&exam{answers: []string{tests(t, foreign, "false")}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || said(e.seen[0]) != nil || e.ran != 0 {
		t.Fatal(got, e.seen, e.ran)
	}
	if _, log := e.actions(t); len(e.asked) != 2 || len(e.tries(t)) != 0 || e.guides[0] != "the packs" || !strings.Contains(log, `"left_out":1`) {
		t.Errorf("%d questions, tries %v, guide %q, %s", len(e.asked), e.tries(t), e.guides[0], log)
	}
}

// slowBox is the sandbox of an exam with a clock of its own. A script with the word HANG never ends, one
// with HOG runs out of memory after 100 seconds, with ONCE only the first time, and with LATER both only do
// so on the finished change.
type slowBox struct {
	examBox
	now     time.Time
	bare    bool  // the image has no command timeout, so the sandbox itself has to end a test
	granted []int // the seconds that each run took until it was killed
	runs    int
}

func (s *slowBox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Role != "" {
		return s.examBox.Run(ctx, r)
	}
	s.runs++
	seconds, err := strconv.Atoi(r.Command[len(r.Command)-1])
	if err != nil {
		return ports.Outcome{}, err
	}
	text := all(ports.Run{Source: r.Source})
	if r.Limits.TimeoutS != seconds+probeGrace {
		return ports.Outcome{}, fmt.Errorf("the sandbox lives %d seconds and the test %d", r.Limits.TimeoutS, seconds)
	}
	if strings.Contains(text, "LATER") && !strings.Contains(text, "\nfile x\n") {
		return ports.Outcome{ExitCode: 1}, nil
	}
	switch {
	case strings.Contains(text, "HOG") && (len(s.granted) == 0 || !strings.Contains(text, "ONCE")):
		took := min(100, seconds)
		s.granted, s.now = append(s.granted, took), s.now.Add(time.Duration(took)*time.Second)
		return ports.Outcome{ExitCode: 137}, nil
	case strings.Contains(text, "HANG") && s.bare:
		s.granted, s.now = append(s.granted, seconds), s.now.Add(time.Duration(r.Limits.TimeoutS)*time.Second)
		return ports.Outcome{}, fmt.Errorf("stopped after %d seconds", r.Limits.TimeoutS)
	case strings.Contains(text, "HANG"):
		s.granted, s.now = append(s.granted, seconds), s.now.Add(time.Duration(seconds)*time.Second)
		return ports.Outcome{ExitCode: 137}, nil
	}
	s.now = s.now.Add(time.Hour) // the clock goes on, and it costs nothing
	return s.examBox.Run(ctx, r)
}

func (s *slowBox) do(ctx context.Context, t *testing.T) Result {
	t.Helper()
	old := probeNow
	probeNow = func() time.Time { return s.now }
	defer func() { probeNow = old }()
	e := s.exam
	r := e.router(t)
	r.Intake, r.models, r.forge, r.gates = examIntake{e}, examModels{e}, examForge{e}, examGates{exam: e}
	r.sandbox, r.writer, r.guide = s, s, "the packs"
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func TestHangingTestsShareOneLimit(t *testing.T) {
	const minutes = 2
	sum := func(list []int) (n int) {
		for _, s := range list {
			n += s
		}
		return n
	}
	for name, c := range map[string]struct {
		scripts []string
		bare    bool
		granted []int
		runs    int
		want    []string
	}{
		"hang before":          {[]string{"# HANG", "# HANG", "false"}, false, []int{120}, 1, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
		"only a hang before":   {[]string{"# HANG"}, false, []int{120}, 1, nil},
		"little time before":   {[]string{"false # HOG ONCE", "# HANG"}, false, []int{100, 20}, 3, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
		"hang after":           {[]string{"# HANG LATER", "# HANG LATER"}, false, []int{120}, 3, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
		"without timeout":      {[]string{"# HANG LATER", "# HANG LATER"}, true, []int{120}, 3, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
		"memory, then a hang":  {[]string{"# HOG LATER", "# HANG LATER"}, false, []int{100, 20}, 4, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
		"what ends is free":    {[]string{"grep new x", "grep new x"}, false, nil, 4, []string{"ticket test 1 passed", "ticket test 2 passed"}},
		"the rest for the end": {[]string{"# HANG LATER", "grep new x"}, false, []int{120}, 3, []string{"ticket test 1 skipped", "ticket test 2 skipped"}},
	} {
		var pairs []string
		for _, s := range c.scripts {
			pairs = append(pairs, wish, s)
		}
		e := (&exam{plant: &plant{cfg: &config.Config{Limits: config.Limits{"check_minutes": minutes}}}, answers: []string{tests(t, pairs...)}}).begin(t, true)
		s := &slowBox{examBox: examBox{exam: e}, bare: c.bare}
		if got := s.do(t.Context(), t); got.State != "opened" || !slices.Equal(said(e.seen[0]), c.want) {
			t.Errorf("%s: %+v, %+v", name, got, e.seen)
		}
		if !slices.Equal(s.granted, c.granted) || s.runs != c.runs || sum(s.granted) > 60*minutes || len(e.tries(t)) != 0 {
			t.Errorf("%s: %d runs, the killed ones had %v seconds, tries %v", name, s.runs, s.granted, e.tries(t))
		}
	}

	// A later run that repairs the request gets no new time.
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	e := (&exam{plant: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, then: stop,
		cfg: &config.Config{Limits: config.Limits{"repair_rounds": 3, "check_minutes": minutes}}}, answers: []string{tests(t, wish, "# HANG LATER")}}).begin(t, true)
	s := &slowBox{examBox: examBox{exam: e}}
	if got := s.do(ctx, t); got.State != "failed" {
		t.Fatal(got)
	}
	e.then = nil
	if got := s.do(t.Context(), t); got.State != "opened" || len(e.wrote) != 2 || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 skipped"}) {
		t.Fatal(got, e.seen)
	}
	if !slices.Equal(s.granted, []int{120}) {
		t.Errorf("the killed runs had %v seconds", s.granted)
	}
}

func TestATestThatDidNotRunProvesNothing(t *testing.T) {
	const (
		none  = `printf 'ok  \tm/a\t0.01s [no tests to run]\n'`
		mixed = none + `; printf 'ok  \tm/b\t0.01s\n'`
		json  = `echo '{"Output":"ok  \tm/a\t0.01s [no tests to run]\n"}'`
		goes  = `cd probes && printf 'module m\n' >go.mod && printf 'package m\nimport "testing"\nfunc TestOne(t *testing.T) {}\n' >m_test.go && GOFLAGS= GOWORK=off go test -count=1 -run `
	)
	for name, c := range map[string]struct{ before, after, want string }{
		"127 before":         {"exit 127", "exit 0", "skipped"},
		"126 before":         {"exit 126", "exit 0", "skipped"},
		"127 before, fails":  {"exit 127", "exit 1", "skipped"},
		"127 after":          {"exit 1", "exit 127", "skipped"},
		"126 after":          {"exit 1", "exit 126", "skipped"},
		"no tests before":    {none, "exit 0", "skipped"},
		"no tests after":     {"exit 1", none, "skipped"},
		"no tests, as JSON":  {"exit 1", json, "skipped"},
		"one package has it": {"exit 1", mixed, "passed"},
		"no tests, and red":  {"exit 1", none + "; exit 1", "failed"},
		"go without a test":  {"exit 1", goes + "TestTwo .", "skipped"},
		"go with a test":     {"exit 1", goes + "TestOne .", "passed"},
	} {
		e := (&exam{answers: []string{tests(t, wish, "if test -f x; then\n"+c.after+"\nelse\n"+c.before+"\nfi")}}).begin(t, true)
		if got := e.do(t.Context(), t); got.State != "opened" || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 " + c.want}) {
			t.Errorf("%s: %+v, %+v", name, got, e.seen)
		}
	}

	// The tester cannot set the mark itself.
	good := tests(t, wish, "grep -q new x")
	e := (&exam{answers: []string{strings.Replace(good, `"repo"`, `"unrun":true,"repo"`, 1), good}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || len(e.asked) != 2 || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 passed"}) {
		t.Error(got, len(e.asked), e.seen)
	}

	// Nothing that a test prints reaches the log of the sandbox, and its exit code does.
	for script, want := range map[string]int{"echo " + probeMark + "; echo ok " + probeMark + " >&2; exit 3": 3, "echo " + probeMark + " no tests to run": 126, "printf " + probeMark: 0, "exit 125": 1} {
		o, err := really(t.Context(), ports.Run{Source: t.TempDir(), Command: []string{"sh", "-c", probeWrap, "sh", script, "WORD", "60"}})
		if err != nil || o.ExitCode != want || o.Log != "WORD begin\nWORD end\n" {
			t.Errorf("%s: %+v %v", script, o, err)
		}
	}
}

func TestSwitchedOffTesterStopsForOpenRequest(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	e := &exam{plant: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, then: stop, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 3}}}}
	e.answers = []string{tests(t, wish, "grep -q two x")}
	e.begin(t, true)
	if got := e.do(ctx, t); got.State != "failed" || e.ran != 2 {
		t.Fatal(got, e.ran)
	}
	e.then = nil
	e.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"tester": false}}
	if got := e.do(t.Context(), t); got.State != "opened" {
		t.Fatal(got)
	}
	if len(e.wrote) != 2 || e.ran != 2 || e.guides[1] != "the packs" {
		t.Errorf("%d runs of the writer, %d of a test, guide %q", len(e.wrote), e.ran, e.guides)
	}
	if len(e.seen) != 1 || slices.ContainsFunc(e.seen[0], func(c contract.Evidence) bool { return strings.HasPrefix(c.Name, "ticket test") }) {
		t.Errorf("the gate got %+v", e.seen)
	}
}
