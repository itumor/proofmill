package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// Several processes write to one log, as the panel and a run do.
func TestSeveralProcesses(t *testing.T) {
	if path := os.Getenv("PROOFMILL_TEST_LOG"); path != "" {
		l, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for range 50 {
			if _, err := l.Append("p", "x", "J", nil); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	path := filepath.Join(t.TempDir(), "a.jsonl")
	var all []*exec.Cmd
	for range 4 {
		c := exec.Command(os.Args[0], "-test.run", "^TestSeveralProcesses$")
		c.Env = append(os.Environ(), "PROOFMILL_TEST_LOG="+path)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		all = append(all, c)
	}
	for _, c := range all {
		if err := c.Wait(); err != nil {
			t.Error(err)
		}
	}
	if recs, err := Read(path); err != nil || len(recs) != 200 {
		t.Fatal(len(recs), err)
	}
}

func TestHiddenChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, _ := Open(path)
	for range 3 {
		l.Append("me", "x", "J", map[string]int{"n": 1})
	}
	seq, hash := l.Checkpoint()
	orig, _ := os.ReadFile(path)
	lines := strings.SplitAfter(string(orig), "\n")
	for name, c := range map[string]struct{ text, want string }{
		"untouched (control)":     {string(orig), ""},
		"added field":             {strings.Replace(string(orig), `{"seq":2`, `{"note":"approved","seq":2`, 1), "changed"},
		"same key twice":          {strings.Replace(string(orig), `{"seq":2`, `{"actor":"eve","seq":2`, 1), "changed"},
		"added space":             {strings.Replace(string(orig), `{"seq":2`, `{ "seq":2`, 1), "changed"},
		"not JSON":                {lines[0] + "x\n" + lines[2], "changed"},
		"empty line":              {lines[0] + "\n" + lines[1] + lines[2], "changed"},
		"swapped":                 {lines[1] + lines[0] + lines[2], "removed"},
		"last line cut in half":   {strings.TrimSuffix(string(orig), "\"}\n"), "truncated"},
		"last line without break": {strings.TrimSuffix(string(orig), "\n"), "truncated"},
	} {
		os.WriteFile(path, []byte(c.text), 0o600)
		if _, got, err := Verify(path, seq, hash); err != nil || got != c.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestCrashWhileWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, _ := Open(path)
	l.Append("me", "one", "J", nil)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	io.WriteString(f, `{"seq":2,"prev":"`)
	f.Close()
	for _, open := range []func() (*Log, error){func() (*Log, error) { return l, nil }, func() (*Log, error) { return Open(path) }} {
		l, err := open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Append("me", "next", "J", nil); err != nil {
			t.Fatal(err)
		}
	}
	if recs, err := Read(path); err != nil || len(recs) != 3 {
		t.Error(len(recs), err)
	}
	// A log that lost records while it was open is not continued.
	os.Truncate(path, 10)
	if _, err := l.Append("me", "x", "J", nil); err == nil {
		t.Error("wrote behind a cut")
	}
}

func TestExport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, _ := Open(path)
	for range 5 {
		l.Append("me", "x", "J", nil)
	}
	next, total := 0, 0
	for range 4 {
		recs, n, err := Export(path, next, 2)
		if err != nil {
			t.Fatal(err)
		}
		next, total = n, total+len(recs)
	}
	if total != 5 || next != 6 {
		t.Error(total, next)
	}
}

func usd(v float64) contract.Usage {
	return contract.Usage{InputTokens: 10, USD: v, Measured: true}
}

func TestLimits(t *testing.T) {
	for name, c := range map[string]struct {
		run, day float64
		use      []contract.Usage
		want     string
	}{
		"below (control)":   {1, 5, []contract.Usage{usd(.5), usd(.5)}, ""},
		"run":               {1, 5, []contract.Usage{usd(.5), usd(.6)}, "usd_per_run"},
		"day":               {9, 1, []contract.Usage{usd(.5), usd(.6)}, "usd_per_day"},
		"nothing allowed":   {0, 5, []contract.Usage{usd(.01)}, "usd_per_run"},
		"exactly the day":   {9, 1, []contract.Usage{usd(.5), usd(.5)}, ""},
		"nothing known":     {1, 5, []contract.Usage{{}}, "no price"},
		"no price":          {1, 5, []contract.Usage{{InputTokens: 5}}, "no price"},
		"not a number":      {1, 5, []contract.Usage{usd(math.NaN())}, "impossible"},
		"infinite":          {1, 5, []contract.Usage{usd(math.Inf(1))}, "impossible"},
		"negative":          {1, 5, []contract.Usage{usd(-3)}, "impossible"},
		"negative tokens":   {1, 5, []contract.Usage{{InputTokens: -3, Measured: true}}, "impossible"},
		"no limit":          {math.Inf(1), math.Inf(1), []contract.Usage{usd(1e9), {InputTokens: 5}}, ""},
		"no run limit":      {math.Inf(1), 1, []contract.Usage{usd(.5), usd(.6)}, "usd_per_day"},
		"unknown for a day": {math.Inf(1), 5, []contract.Usage{{}}, "no price"},
		"no limit, broken":  {math.Inf(1), math.Inf(1), []contract.Usage{usd(math.Inf(1))}, "impossible"},
		"free own machine":  {1, 5, []contract.Usage{usd(0)}, ""},
	} {
		l, _ := Open(filepath.Join(t.TempDir(), "a.jsonl"))
		ctx, done := Watch(t.Context(), l, "me", "J", c.run, c.day)
		var err error
		for _, u := range c.use {
			err = Report(ctx, "writer", "m", u)
		}
		stopped := Limit(ctx)
		if c.want == "" && (err != nil || stopped != nil || ctx.Err() != nil) {
			t.Errorf("%s: %v %v", name, err, stopped)
		}
		if c.want != "" && (!errors.Is(err, ErrLimit) || stopped == nil || !strings.Contains(stopped.Error(), c.want) || ctx.Err() == nil) {
			t.Errorf("%s: %v %v", name, err, stopped)
		}
		done()
	}
	if Report(context.Background(), "", "", usd(1)) == nil {
		t.Error("a call without a meter is silent")
	}
}

func TestDayLimitAcrossRunsAndRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, _ := Open(path)
	ctx, _ := Watch(t.Context(), l, "me", "J-1", 9, 1)
	Report(ctx, "writer", "m", usd(.7))
	l, _ = Open(path)
	ctx, _ = Watch(t.Context(), l, "me", "J-2", 9, 1)
	if ctx.Err() != nil {
		t.Fatal("stopped too early")
	}
	if Report(ctx, "writer", "m", usd(.7)) == nil {
		t.Error("two runs passed the limit of the day together")
	}
	if ctx, _ = Watch(t.Context(), l, "me", "J-3", 9, 1); Limit(ctx) == nil {
		t.Error("a new run started after the limit of the day")
	}
	// Another process that opened the log earlier.
	path = filepath.Join(t.TempDir(), "b.jsonl")
	early, _ := Open(path)
	other, _ := Open(path)
	if ctx, _ = Watch(t.Context(), early, "me", "J-4", 9, 1); Limit(ctx) != nil {
		t.Error("control:", Limit(ctx))
	}
	ctx, _ = Watch(t.Context(), other, "me", "J-5", 9, 1)
	Report(ctx, "writer", "m", usd(1))
	if ctx, _ = Watch(t.Context(), early, "me", "J-6", 9, 1); Limit(ctx) == nil {
		t.Error("the use of another process does not count")
	}
}

// The clock of the machine jumps over midnight and back. What this day cost before the jump still counts, or
// each jump would give a whole new budget.
func TestAClockThatJumpsGivesNoNewBudget(t *testing.T) {
	at := func(l *Log, days int, used float64) {
		t.Helper()
		if _, err := l.Append("me", "usage", "J", ProjectSpend{Spend{"writer", "m", usd(used)}, "A"}); err != nil {
			t.Fatal(err)
		}
		if days == 0 {
			return
		}
		b, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatal(err)
		}
		recs, _ := parse(b, Record{})
		last := &recs[len(recs)-1]
		last.At = time.Now().UTC().AddDate(0, 0, days).Format(time.RFC3339Nano)
		last.Hash = last.sum()
		var all []byte
		for _, r := range recs {
			line, _ := json.Marshal(r)
			all = append(append(all, line...), '\n')
		}
		if err := os.WriteFile(l.path, all, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, days := range []int{1, -1} {
		path := filepath.Join(t.TempDir(), "a.jsonl")
		for _, one := range []struct {
			days int
			usd  float64
		}{{0, .7}, {days, .1}, {0, .2}} {
			l, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			at(l, one.days, one.usd)
		}
		l, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if used, _, _ := l.Today(); math.Abs(used-.9) > 1e-9 {
			t.Errorf("a jump of %d days: today cost %.2f, want 0.90", days, used)
		}
		if used := l.projectToday("A").usd; math.Abs(used-.9) > 1e-9 {
			t.Errorf("a jump of %d days: the project cost %.2f today, want 0.90", days, used)
		}
	}
}

func TestSettle(t *testing.T) {
	l, _ := Open(filepath.Join(t.TempDir(), "a.jsonl"))
	ctx, _ := Watch(t.Context(), l, "me", "J", 1, 5)
	Report(ctx, "writer", "m", usd(.4))
	if err := Settle(ctx, usd(.4)); err != nil {
		t.Error(err)
	}
	if n, _ := l.Checkpoint(); n != 1 {
		t.Error("the same call was booked twice")
	}
	// The next stage returns only its own use. What Report booked before does not hide it.
	if err := Settle(ctx, usd(.7)); !errors.Is(err, ErrLimit) {
		t.Error("late usage does not count:", err)
	}
	if got := l.today().usd; math.Abs(got-1.1) > 1e-9 {
		t.Error(got)
	}
}

func TestOTLP(t *testing.T) {
	var got []byte
	code := 200
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" && r.Header.Get("Content-Type") == "application/json" {
			got, _ = io.ReadAll(r.Body)
		}
		w.WriteHeader(code)
	}))
	defer s.Close()
	dir := t.TempDir()
	l, _ := Open(File(dir))
	for i := range 2 {
		job := "J-" + strconv.Itoa(i)
		l.Append("me", "gate.start", job, nil)
		l.Append("me", "plan", job, map[string]string{"scope": "text of a ticket"})
		l.Append("me", "usage", job, Spend{"writer", "m", usd(.5)})
		l.Append("me", "job.opened", job, nil)
	}
	l.Append("me", "gate.start", "J-9", nil) // still running
	code = 500
	if _, err := SendNew(t.Context(), s.URL, dir); err == nil {
		t.Error("a refused export is silent")
	}
	code = 200
	if n, err := SendNew(t.Context(), s.URL, dir); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if bytes.Contains(got, []byte("text of a ticket")) || !bytes.Contains(got, []byte(`{"doubleValue":0.5}`)) {
		t.Errorf("%s", got)
	}
	var doc map[string]any
	if json.Unmarshal(got, &doc) != nil {
		t.Error("not JSON")
	}
	if n, err := SendNew(t.Context(), s.URL, dir); n != 0 || err != nil {
		t.Error("sent twice:", n, err)
	}
}

// A byte that is no UTF-8 comes from outside, for example as the name of a job. The encoder of Go 1.26
// (GOEXPERIMENT=nojsonv2 with a later one) wrote it so that the line read back as changed.
func TestWrongBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("a\xff", "b\xff", "c\xff", map[string]string{"d": "e\xff"}); err != nil {
		t.Fatal(err)
	}
	if n, what, err := Verify(path, 0, ""); what != "" || err != nil {
		t.Error(n, what, err)
	}
}

// A power cut can leave a part of a line. The next record replaces it, and nothing else is lost.
func TestCutLastLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	log, _ := Open(path)
	log.Append("a", "one", "", nil)
	log.Append("a", "two", "", nil)
	whole, _ := os.ReadFile(path)
	for cut := 1; cut < 60; cut += 7 {
		os.WriteFile(path, whole[:len(whole)-cut], 0o600)
		again, err := Open(path)
		if err != nil {
			t.Fatal(cut, err)
		}
		if r, err := again.Append("a", "three", "", nil); err != nil || r.Seq != 2 {
			t.Error(cut, r.Seq, err)
		}
		if _, what, err := Verify(path, 0, ""); what != "" || err != nil {
			t.Error(cut, what, err)
		}
	}
}

// Dollars of a way that nobody bills count for the limits, and each message and record says what they are.
func TestAnEstimate(t *testing.T) {
	for name, guess := range map[string]bool{"billed (control)": false, "estimated": true} {
		file := filepath.Join(t.TempDir(), "a.jsonl")
		l, _ := Open(file)
		ctx, done := Watch(t.Context(), l, "me", "J", .5, 5)
		if guess {
			ctx = Estimate(ctx)
		}
		err := Report(ctx, "writer", "m", usd(.6))
		done()
		if !errors.Is(err, ErrLimit) || strings.Contains(err.Error(), "estimate that is not billed") != guess {
			t.Errorf("%s: %v", name, err)
		}
		ctx, done = Watch(t.Context(), l, "me", "K", 9, 5)
		if guess {
			ctx = Estimate(ctx)
		}
		if err := Settle(ctx, contract.Usage{USD: 1, Measured: true}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		done()
		recs, _ := l.Records()
		for _, r := range recs {
			if r.Action == "usage" && strings.Contains(string(r.Detail), `"estimated":true`) != guess {
				t.Errorf("%s: %s", name, r.Detail)
			}
		}
		// A new process knows it from the log.
		l, _ = Open(file)
		ctx, done = Watch(t.Context(), l, "me", "L", 9, 1)
		if err := Limit(ctx); err == nil || strings.Contains(err.Error(), "estimate that is not billed") != guess {
			t.Errorf("%s: %v", name, err)
		}
		done()
	}
}
