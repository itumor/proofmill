package checks

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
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

// cases writes 20 of them, and gives the folder.
func cases(t *testing.T) string {
	t.Helper()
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
	return dir
}

// good finds every defect and complains about nothing else.
func good(n int) string {
	if n <= 10 {
		return finding("a.go", 21)
	}
	return approve
}

func TestScore(t *testing.T) {
	dir := cases(t)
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

// prompted is a reviewer that misses the first defects, as many as its prompt says.
type prompted struct {
	*reviewer
	misses map[string]int
	runs   atomic.Int32
}

func (p *prompted) Run(ctx context.Context, run ports.Run) (ports.Outcome, error) {
	p.runs.Add(1)
	b, err := os.ReadFile(filepath.Join(run.Source, "PROMPT.md"))
	if err != nil {
		return ports.Outcome{}, err
	}
	misses, ok := p.misses[string(b)]
	if !ok {
		return ports.Outcome{}, fmt.Errorf("a prompt that nobody gave: %q", b)
	}
	r := reviewer{answer: func(n int) string {
		if n <= misses {
			return approve
		}
		return good(n)
	}}
	return r.Run(ctx, run)
}

func TestScoreOfAPrompt(t *testing.T) {
	dir, data, files := cases(t), t.TempDir(), t.TempDir()
	const better, worse = "Look twice.\n", "Look once.\n"
	file := func(name, text string) string {
		name = filepath.Join(files, name)
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	p := &prompted{reviewer: &reviewer{}, misses: map[string]int{reviewPrompt: 2, better: 0, worse: 4}}
	ports.Register("sandbox", "prompted", func(ports.Env) (ports.Sandbox, error) { return p, nil })
	ports.Register("model_choice", "prompted", func(ports.Env) (ports.Models, error) { return p, nil })
	on := func(s map[string]any) config.Feature { return config.Feature{On: true, Settings: s} }
	fake := map[string]any{"provider": "prompted"}
	c := &config.Config{Routes: []config.Route{{}}, Features: map[string]config.Feature{"sandbox": on(fake), "model_choice": on(fake), "audit": on(nil)}}
	measure := func(args ...string) (string, error) {
		return printed(t, func() error {
			return command.All["review-score"].Run(t.Context(), command.Env{Config: c, Data: data, Actor: "a"}, args)
		})
	}

	for name, c := range map[string]struct {
		args []string
		want string // the score
		hash string
		ok   bool
	}{
		"the built-in one":           {[]string{dir}, "found 8 of 10 defects, 0 false alarms", "", true},
		"finds more":                 {[]string{dir, "--prompt", file("better", better)}, "found 10 of 10 defects, 0 false alarms", better, true},
		"finds two fewer":            {[]string{"--prompt", file("worse", worse), dir}, "found 6 of 10 defects, 0 false alarms", worse, false},
		"the built-in one as a file": {[]string{dir, "--prompt=" + file("same", reviewPrompt)}, "found 8 of 10 defects, 0 false alarms", reviewPrompt, true},
	} {
		out, err := measure(c.args...)
		if !strings.Contains(out, c.want) || (err == nil) != c.ok {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		line := fmt.Sprintf("\nprompt: sha256 %x\n", sha256.Sum256([]byte(c.hash)))
		if c.hash == "" && strings.Contains(out, "prompt:") || c.hash != "" && !strings.Contains(out, line) {
			t.Errorf("%s: the hash of the prompt is wrong:\n%s", name, out)
		}
	}
	recs, err := audit.Read(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	booked := 0
	for _, r := range recs {
		if r.Action == "usage" {
			booked++
		}
	}
	if booked != 4*20 {
		t.Errorf("%d questions are booked, want %d", booked, 4*20)
	}

	p.runs.Store(0)
	for name, args := range map[string][]string{
		"empty":        {dir, "--prompt", file("empty", "")},
		"only spaces":  {dir, "--prompt", file("spaces", " \n\t\n")},
		"no such file": {dir, "--prompt", filepath.Join(files, "none")},
		"a folder":     {dir, "--prompt", files},
		"no name":      {dir, "--prompt"},
		"no folder":    {"--prompt", file("better", better)},
		"two folders":  {dir, dir},
		"unknown flag": {dir, "--promt", "x"},
	} {
		if out, err := measure(args...); err == nil || out != "" || p.runs.Load() != 0 {
			t.Errorf("%s: %v after %d questions\n%s", name, err, p.runs.Load(), out)
		}
	}
}
