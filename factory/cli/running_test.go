package cli

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

func actions(t *testing.T, log string) (out []string) {
	t.Helper()
	recs, err := audit.Read(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		out = append(out, r.Action)
	}
	return out
}

// under starts a run with these settings, without the orchestrator.
func under(t *testing.T, text string) (l *running, file, log string) {
	t.Helper()
	file = configured(t, text)
	load := func() (*config.Config, error) { return config.Load(file, config.ChangesFile(filepath.Dir(file))) }
	c, err := load()
	if err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(t.TempDir(), "audit.jsonl")
	a, err := audit.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	return &running{load: load, log: a, who: "test", c: c}, file, log
}

const modelled = sound + `models:
  writer: { harness: opencode, provider: openai-compatible, url: "http://127.0.0.1:1/v1", model: small }
limits: { usd_per_run: 3 }
`

func TestARunFollowsTheSettings(t *testing.T) {
	l, file, log := under(t, modelled)
	first := l.newest()
	if l.newest() != first {
		t.Fatal("control: nothing changed")
	}
	write := func(text string) { os.WriteFile(file, []byte(text), 0o600) }
	bigger := strings.NewReplacer("usd_per_run: 3", "usd_per_run: 4", "model: small", "model: big").Replace(modelled)

	write(bigger)
	second := l.newest()
	if second == first || second.Limit("usd_per_run") != 4 || second.Models["writer"].Model != "big" {
		t.Errorf("%+v %+v", second.Limits, second.Models)
	}
	if first.Limit("usd_per_run") != 3 || first.Models["writer"].Model != "small" {
		t.Error("a job under way got other settings")
	}
	// Broken in every way that a file can be. The run goes on and says it once.
	for name, text := range map[string]string{
		"half a file":     bigger[:strings.Index(bigger, "work.sh")],
		"empty":           "",
		"no such pair":    strings.Replace(bigger, "opencode", "claude-code", 1),
		"a missing key":   strings.Replace(bigger, "model: big", "model: other, key: 'env:PROOFMILL_"+"NOT_THERE'", 1),
		"no known price":  strings.Replace(bigger, "provider: openai-compatible", "provider: openai, key: 'env:PROOFMILL_"+"TEST_FORGE'", 1),
		"the same review": strings.Replace(bigger, "limits:", "  reviewer: { harness: opencode, provider: openai-compatible, url: \"http://127.0.0.1:1/v1\", model: big }\nlimits:", 1),
	} {
		before := len(actions(t, log))
		write(text)
		if l.newest() != second || l.newest() != second {
			t.Errorf("%s: other settings", name)
		}
		if got := actions(t, log)[before:]; len(got) != 1 || got[0] != "config.kept" {
			t.Errorf("%s: the log says %v", name, got)
		}
		write(bigger)
		if l.newest() != second {
			t.Errorf("%s: not good again", name)
		}
	}
	typed := "ghp_" + "FAKE0123456789" // a key at the wrong place
	write(strings.Replace(bigger, "limits:", typed+": 1\nlimits:", 1))
	if l.newest() != second || !strings.Contains(l.said, typed) {
		t.Error("control:", l.said)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), typed) {
		t.Error("the log holds a key that somebody typed at the wrong place")
	}
	os.Remove(file)
	if l.newest() != second {
		t.Error("a missing file stopped the run")
	}

	// A project or a connection waits for the next run. Only models, ways and limits change.
	write(strings.Replace(bigger, "a/two", "a/three", 1))
	if c := l.newest(); c.Routes[0].To.Repos[0] != "a/two" {
		t.Error("the route changed below a run")
	}
	write(bigger)
	os.WriteFile(config.ChangesFile(filepath.Dir(file)), []byte("limits: { parallel: 7 }\n"), 0o600)
	if c := l.newest(); c.Limit("parallel") != 7 || c.Limit("usd_per_run") != 4 {
		t.Error("the changes of the panel do not count")
	}
	if strings.Contains(strings.Join(actions(t, log), " "), "config.used config.used config.used") {
		t.Error("one change is in the log more than once")
	}
}

func agentOf(t *testing.T, flow string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(flow)
	if err != nil {
		t.Fatal(err)
	}
	var front struct{ Agent map[string]any }
	if err := json.Unmarshal([]byte(strings.Split(string(b), "---\n")[1]), &front); err != nil {
		t.Fatal(err)
	}
	return front.Agent
}

func TestTheOrchestratorFollowsTheLimits(t *testing.T) {
	look = 5 * time.Millisecond
	t.Cleanup(func() { look = 5 * time.Second })
	l, file, _ := under(t, modelled)
	flow, err := workflow(l.c, quiet{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(filepath.Dir(flow), "pass", "sortie.db")
	os.WriteFile(db, nil, 0o600)
	before := agentOf(t, flow)
	ctx, end := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { defer close(over); follow(ctx, l, l.c, flow, func() int { return 0 }) }()
	os.WriteFile(file, []byte(strings.Replace(modelled, "usd_per_run: 3", "usd_per_run: 1, usd_per_day: 50, parallel: 9", 1)), 0o600)
	for stop := time.Now().Add(20 * time.Second); agentOf(t, flow)["max_concurrent_agents"] != 9.0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(stop) {
			t.Fatal(agentOf(t, flow))
		}
	}
	end()
	<-over
	after := agentOf(t, flow)
	// A job from before may still use its 3 dollars. The router holds the others to 1.
	if after["max_cost_usd"] != 3.0 || after["max_daily_cost_usd"] != 50.0 {
		t.Errorf("%v", after)
	}
	for _, same := range []string{"kind", "max_turns", "max_sessions", "turn_timeout_ms"} {
		if after[same] != before[same] {
			t.Error(same, "changed:", before[same], after[same])
		}
	}
	if _, err := os.Stat(db); err != nil {
		t.Error("the database of the run is gone:", err)
	}
}

func TestLimitNeedsItsOwnFile(t *testing.T) {
	flow := filepath.Join(t.TempDir(), "WORKFLOW.md")
	if err := limit(flow, &config.Config{}, 0); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	os.WriteFile(flow, []byte("---\nnot json\n---\n"), 0o600)
	if err := limit(flow, &config.Config{}, 0); err == nil {
		t.Error("changed a file that it cannot read")
	}
}

// To the orchestrator 0 is no limit, and that never goes back to an amount while jobs may still run.
func TestNoLimitForTheOrchestrator(t *testing.T) {
	free := &config.Config{Limits: config.Limits{"parallel": math.Inf(1), "usd_per_run": math.Inf(1), "usd_per_day": math.Inf(1)}}
	flow, err := workflow(&config.Config{}, quiet{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if a := agentOf(t, flow); a["max_concurrent_agents"] != 4.0 || a["max_cost_usd"] != 5.0 || a["max_daily_cost_usd"] != 20.0 {
		t.Fatal("control:", a)
	}
	for _, c := range []*config.Config{free, {}} {
		if err := limit(flow, c, 0); err != nil {
			t.Fatal(err)
		}
		if a := agentOf(t, flow); a["max_concurrent_agents"] != float64(places(c)) || a["max_cost_usd"] != 0.0 || a["max_daily_cost_usd"] != 0.0 {
			t.Error(a)
		}
	}
	if places(free) < 1000 {
		t.Error("a limit after all:", places(free))
	}
	if flow, err = workflow(free, quiet{}, t.TempDir()); err != nil || agentOf(t, flow)["max_cost_usd"] != 0.0 {
		t.Error(err)
	}
	if b, err := json.Marshal(shown(free)); err != nil || !strings.Contains(string(b), `"usd_per_day":"none"`) {
		t.Errorf("the log: %s %v", b, err)
	}
}
