package checks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// biller books each question like the model proxy does, and stops when the meter says so.
type biller struct {
	*reviewer
	use contract.Usage
}

func (b biller) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if err := audit.Report(ctx, r.Role, "m", b.use); err != nil {
		return ports.Outcome{Usage: b.use}, err
	}
	o, err := b.reviewer.Run(ctx, r)
	o.Usage = b.use
	return o, err
}

func TestScoreReport(t *testing.T) {
	dir := t.TempDir()
	for n, text := range map[int]string{1: "title: t\nbody: b\ndefect: { file: a.go, from: 20, to: 22, what: the bug }\n", 11: "title: t\nbody: b\n"} {
		c := filepath.Join(dir, fmt.Sprintf("%02d-x", n))
		if err := errors.Join(os.Mkdir(c, 0o700), os.WriteFile(filepath.Join(c, "case.yaml"), []byte(text), 0o600),
			os.WriteFile(filepath.Join(c, "change.diff"), fmt.Appendf(nil, "+case %d\n", n), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	good := func(n int) string {
		if n == 1 {
			return finding("a.go", 21)
		}
		return approve
	}
	never := func(int) string { return "" }
	measured := contract.Usage{InputTokens: 100, OutputTokens: 10, USD: 1.25, Measured: true}
	day := time.Date(2026, 1, 2, 23, 30, 0, 0, time.FixedZone("west", -3600)) // already the next day in UTC
	const broken = "the score may show a broken setup"

	for _, c := range []struct {
		name     string
		answer   func(int) string
		use      contract.Usage
		run, day float64
		want     []string
		broken   bool
	}{
		{"good and measured", good, measured, 5, 20, []string{"cost: 2.50 US dollars, 200 input and 20 output tokens",
			"no usable answer: 0 of 2 cases", "found 1 of 1 defects, 0 false alarms on 1 clean changes"}, false},
		{"never answers", never, measured, 5, 20, []string{"cost: 5.00 US dollars, 400 input and 40 output tokens", // each is asked twice
			"no usable answer: 2 of 2 cases", "found 0 of 1 defects, 1 false alarms on 1 clean changes"}, true},
		{"estimated", good, contract.Usage{InputTokens: 100, OutputTokens: 10, USD: 1.25, Measured: true, Estimated: true}, 5, 20, []string{
			"cost: 2.50 US dollars, 200 input and 20 output tokens (estimate, not billed)", "no usable answer: 0 of 2 cases"}, false},
		{"highest price", good, contract.Usage{USD: 1.25}, 5, 20, []string{
			"cost: 2.50 US dollars, 0 input and 0 output tokens (not measured in full: the highest possible price counts for a call that did not say what it used)"}, false},
		{"over the limit of a question", good, measured, 1, 20, []string{"no usable answer: 2 of 2 cases"}, true},
		{"the limit of the day is used up", good, measured, 5, 0, []string{"no usable answer: 2 of 2 cases"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &reviewer{answer: c.answer}
			box := metered{biller{r, c.use}, audit.Discard(), "me", c.run, c.day}
			s, err := score(t.Context(), review{env: reviewEnv(true)}, box, r, dir)
			if err != nil {
				t.Fatal(err)
			}
			text := s.report(day)
			lines := strings.Split(text, "\n")
			for _, w := range append(c.want, "model: m/reviewer", "date: 2026-01-03") {
				if !slices.Contains(lines, w) {
					t.Errorf("no line %q in\n%s", w, text)
				}
			}
			if strings.Contains(text, broken) != c.broken {
				t.Errorf("a hint at the setup: want %v in\n%s", c.broken, text)
			}
			if !strings.HasPrefix(lines[len(lines)-1], "found ") {
				t.Errorf("the score is not the last line:\n%s", text)
			}
			if c.broken && !strings.Contains(text, "01-x: missed: the bug (") {
				t.Errorf("the miss or its reason is not named:\n%s", text)
			}
		})
	}

	if got := cost(contract.Usage{}); got != "not measured, 0 input and 0 output tokens" {
		t.Error(got)
	}
	if got := cost(contract.Usage{InputTokens: 3, OutputTokens: 2}); got != "not measured, 3 input and 2 output tokens" {
		t.Error(got)
	}

	// The use stands in the audit log of the data folder, so that it counts for the day.
	log, err := audit.Open(audit.File(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	r := &reviewer{answer: good}
	if _, err := score(t.Context(), review{env: reviewEnv(true)}, metered{biller{r, measured}, log, "me", 5, 20}, r, dir); err != nil {
		t.Fatal(err)
	}
	if usd, _, err := log.Today(); err != nil || usd != 2.5 {
		t.Errorf("booked %v, %v", usd, err)
	}
}
