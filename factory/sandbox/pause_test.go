package sandbox

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// server returns the sandbox of one job whose writer has the models a and b. Each job has its own one.
func server(t *testing.T, url string, failover bool) *core {
	t.Helper()
	prices := map[string]any{"a": map[string]any{"input": 1, "output": 2}, "b": map[string]any{"input": 3, "output": 4}}
	c, err := newCore(ports.Env{Data: t.TempDir(), Config: &config.Config{
		Models:   map[string]config.Model{"writer": {Provider: "openai-compatible", Model: "a", URL: url}},
		Further:  map[string][]string{"writer": {"b"}},
		Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{"prices": prices, "failover": failover}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func jobOf(key string) ports.Run {
	return ports.Run{Role: "writer", Ticket: contract.Ticket{Key: key}, Limits: contract.Limits{USD: 5}}
}

// says runs a proxy that prints these events, and returns the error of a worker that failed meanwhile.
func says(t *testing.T, c *core, events ...string) error {
	t.Helper()
	way, err := c.way(jobOf("J-1"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `read config; printf '%s\n' "$@"`, "sh", `{"type":"ready"}`)
	cmd.Args = append(append(cmd.Args, events...), `{"type":"end"}`)
	s, err := c.start(t.Context(), cmd, way, jobOf("J-1"), func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	return s.end(func() {}).explain(ports.Outcome{ExitCode: 1}, nil)
}

const no = `{"type":"refused","text":"the model server answered with status 429"}`

func limit(model string, until time.Time) string {
	if until.IsZero() {
		return `{"type":"paused","model":"` + model + `"}`
	}
	return `{"type":"paused","model":"` + model + `","until":"` + until.Format(time.RFC3339Nano) + `"}`
}

func TestPausedModelIsShared(t *testing.T) {
	until := time.Now().Add(time.Hour).UTC()
	const url = "http://shared.test/v1"
	if _, err := server(t, url, false).way(jobOf("J-0")); err != nil {
		t.Fatal("control:", err)
	}
	err := says(t, server(t, url, false), no, limit("a", until))
	p, ok := errors.AsType[*ports.Pause](err)
	if !ok || p.Model != "a" || !p.Until.Equal(until) || !strings.Contains(err.Error(), "status 429") {
		t.Fatalf("the run that met the limit: %v", err)
	}

	// Another job, with a sandbox of its own, does not start a run.
	_, err = server(t, url+"/", false).way(jobOf("J-2"))
	if p, ok := errors.AsType[*ports.Pause](err); !ok || p.Model != "a" || !p.Until.Equal(until) {
		t.Errorf("another job: %v", err)
	}
	if _, err := server(t, "http://other.test/v1", false).way(jobOf("J-2")); err != nil {
		t.Error("another server:", err)
	}
	// With failover it starts with the next model, at the price of that one.
	way, err := server(t, url, true).way(jobOf("J-3"))
	if err != nil {
		t.Fatal("failover:", err)
	}
	if m := way.Model; m.Model != "b" || m.Price.Input != 3 || len(m.Next) != 1 || m.Next[0].Model != "a" || variables(way, "h")["PROOFMILL_MODEL"] != "b" {
		t.Errorf("failover: %+v", m)
	}
	// Only when all are paused it waits, for the first one that is free again.
	sooner := until.Add(-time.Minute)
	if err := says(t, server(t, url, true), no, limit("b", sooner)); err == nil {
		t.Error("no error")
	}
	_, err = server(t, url, true).way(jobOf("J-4"))
	if p, ok := errors.AsType[*ports.Pause](err); !ok || p.Model != "b" || !p.Until.Equal(sooner) {
		t.Errorf("all are paused: %v", err)
	}
}

func TestPauseEnds(t *testing.T) {
	old := ports.PauseInterval
	ports.PauseInterval = 200 * time.Millisecond
	defer func() { ports.PauseInterval = old }()
	const url = "http://ends.test/v1"
	c := server(t, url, false)
	before := time.Now()
	p, ok := errors.AsType[*ports.Pause](says(t, c, no, limit("a", time.Time{})))
	if !ok || p.Until.Before(before.Add(ports.PauseInterval)) {
		t.Fatalf("no time: %+v", p)
	}
	time.Sleep(time.Until(p.Until))
	if _, err := c.way(jobOf("J-2")); err != nil {
		t.Error("after the interval:", err)
	}
	// The harness asked again by itself, and the model answers.
	const works = `{"type":"usage","input_tokens":1,"output_tokens":1,"measured":true,"model":"a"}`
	ports.PauseInterval = time.Hour
	if err := says(t, c, no, limit("a", time.Time{}), works); err != nil {
		t.Error("a model that works again:", err)
	}
	if _, err := c.way(jobOf("J-2")); err != nil {
		t.Error("a model that works again is still paused:", err)
	}
	// A time from the server stays, because the answer may belong to an older call.
	says(t, c, no, limit("a", time.Now().Add(time.Hour)), works)
	if _, err := c.way(jobOf("J-2")); err == nil {
		t.Error("an older answer ended the pause")
	}
}

// A run that stopped for another reason must not wait for the model.
func TestOtherReasonsAreNoPause(t *testing.T) {
	at := time.Now().Add(time.Hour)
	for name, events := range map[string][]string{
		"spending limit": {no, limit("a", at), `{"type":"limit","text":"the job would pass its limit"}`},
		"another error":  {no, limit("a", at), `{"type":"refused","text":"status 400"}`},
	} {
		c := server(t, "http://"+strings.ReplaceAll(name, " ", "-")+".test/v1", false)
		if err := says(t, c, events...); err == nil || errors.As(err, new(*ports.Pause)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s := spending{pause: &ports.Pause{Model: "a"}}
	if err := s.explain(ports.Outcome{}, nil); err != nil {
		t.Error("a worker that succeeded:", err)
	}
}
