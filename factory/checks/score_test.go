package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// reviewer answers each case with a function of its number. Cases 1 to 10 have a defect in line 20.
type reviewer struct {
	mu       sync.Mutex
	answer   func(n int) string
	notReady error
}

func (r *reviewer) Ready(context.Context, string) error { return r.notReady }
func (r *reviewer) Worker(role string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Command: []string{"c"}, Model: "m/" + role}, nil
}
func (r *reviewer) Run(_ context.Context, run ports.Run) (ports.Outcome, error) {
	b, err := os.ReadFile(filepath.Join(run.Source, "change.diff"))
	if err != nil {
		return ports.Outcome{}, err
	}
	var n int
	fmt.Sscanf(string(b), "+case %d", &n)
	return ports.Outcome{Usage: contract.Usage{InputTokens: 1, Measured: true}}, os.WriteFile(filepath.Join(run.Result, "review.json"), []byte(r.answer(n)), 0o600)
}

func finding(file string, line int) string {
	b, _ := json.Marshal(verdict{"reject", []Finding{{file, line, "major", "x"}}})
	return string(b)
}

func TestScore(t *testing.T) {
	dir := t.TempDir()
	for n := 1; n <= 20; n++ {
		c := filepath.Join(dir, fmt.Sprintf("%02d-x", n))
		os.Mkdir(c, 0o700)
		text := "title: t\nbody: b\n"
		if n <= 10 {
			text += "defect: { file: a.go, from: 20, to: 22, what: w, also: [other.go, \"a.go:60\"] }\n"
		}
		os.WriteFile(filepath.Join(c, "case.yaml"), []byte(text), 0o600)
		os.WriteFile(filepath.Join(c, "change.diff"), []byte(fmt.Sprintf("+case %d\n", n)), 0o600)
	}
	good := func(n int) string {
		if n <= 10 {
			return finding("a.go", 21)
		}
		return approve
	}
	for _, c := range []struct {
		name          string
		answer        func(int) string
		found, alarms int
		ok            bool
	}{
		{"good", good, 10, 0, true},
		{"just good enough", func(n int) string {
			switch {
			case n <= 2:
				return approve
			case n >= 19:
				return finding("a.go", 1)
			}
			return good(n)
		}, 8, 2, true},
		{"misses three", func(n int) string {
			if n <= 3 {
				return approve
			}
			return good(n)
		}, 7, 0, false},
		{"three false alarms", func(n int) string {
			if n >= 18 {
				return finding("a.go", 1)
			}
			return good(n)
		}, 10, 3, false},
		{"always approves", func(int) string { return approve }, 0, 0, false},
		{"always complains", func(int) string { return finding("a.go", 21) }, 10, 10, false},
		{"complains about the wrong place", func(n int) string {
			if n <= 10 {
				return finding("a.go", 90)
			}
			return approve
		}, 0, 0, false},
		{"finds the cause in the other file", func(n int) string {
			if n <= 10 {
				return finding("other.go", 900)
			}
			return approve
		}, 10, 0, true},
		{"points to the other line that shows the cause", func(n int) string {
			if n <= 10 {
				return finding("./a.go", 60)
			}
			return approve
		}, 10, 0, true},
		{"points beside the other line", func(n int) string {
			if n <= 10 {
				return finding("a.go", 61)
			}
			return approve
		}, 0, 0, false},
		{"never answers", func(int) string { return "" }, 0, 10, false},
	} {
		r := &reviewer{answer: c.answer}
		s, err := score(context.Background(), review{env: reviewEnv(true)}, r, r, dir)
		if err != nil {
			t.Fatal(err)
		}
		if s.Found != c.found || s.Alarms != c.alarms || s.OK() != c.ok || s.Usage.InputTokens < 20 {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
	r := &reviewer{answer: good, notReady: errors.New("no image")}
	if _, err := score(context.Background(), review{env: reviewEnv(true)}, r, r, dir); err == nil || err.Error() != "no image" {
		t.Error("a missing image must stop the measurement before the first case:", err)
	}
	if _, err := score(context.Background(), review{env: reviewEnv(true)}, &reviewer{}, &reviewer{}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "no cases") {
		t.Error("an empty folder must not pass:", err)
	}
}
