package provider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/quota"
	"github.com/itumor/proofmill/factory/trace"
)

// A program says what it is in the answer of resolve.
func TestAProgramDescribesItsWay(t *testing.T) {
	const image = `"harness":"opencode","provider":"anthropic","model":"m"`
	for name, c := range map[string]struct {
		body, title, about string
		guess              bool
		needs              string
	}{
		"in full":        {`echo '{"output":{` + image + `,"title":"Our gateway","about":"The team pays it.","estimated":true,"needs":["Ask the team for access."]}}'`, "Our gateway", "The team pays it.", true, "Ask the team for access."},
		"nothing of it":  {`echo '{"output":{` + image + `}}'`, "exec:/bin/sh ./p.sh", "does not describe itself", false, ""},
		"it is broken":   {`echo no; exit 1`, "exec:/bin/sh ./p.sh", "does not describe itself", false, "The program does not answer: "},
		"a wrong answer": {`echo '{"output":{` + image + `,"title":7}}'`, "exec:/bin/sh ./p.sh", "does not describe itself", false, "The program does not answer: "},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "p.sh"), []byte(c.body), 0o600)
		cfg := &config.Config{Dir: dir, Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{"on": true, "provider": "exec:/bin/sh ./p.sh"}}}}
		all := ports.Reach(ports.Env{Config: cfg})
		if len(all) != 1 {
			t.Fatal(name, all)
		}
		w, needs := all[0].Way, strings.Join(all[0].Missing, " ")
		if w.Title != c.title || !strings.Contains(w.About, c.about) || w.Estimated != c.guess || !strings.HasPrefix(needs, c.needs) || c.needs == "" && needs != "" {
			t.Errorf("%s: %+v %q", name, w, needs)
		}
	}
}

// An external sandbox hands over a transcript in its last answer. The same rules hold for it.
func TestAProgramHandsOverATranscript(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_A", "only-they-"+"know-this")
	line := func(text string) string {
		return `{\"type\":\"user\",\"sessionId\":\"11111111-2222-4333-8444-555555555555\",\"message\":{\"content\":\"` + text + `\"}}\n`
	}
	for name, c := range map[string]struct{ text, want string }{
		"good (control)": {line("Fix it"), "transcript.kept"},
		"none":           {"", ""},
		"not one":        {"hello", "transcript.dropped"},
	} {
		p, _ := parse(t, `cat > in; case "$1" in start) echo '{"output":{"handle":"h"}}';; *) cat answer;; esac`, map[string]any{"env": map[string]any{"A": "env:PROOFMILL_TEST_A"}})
		os.WriteFile(filepath.Join(p.Dir, "answer"), []byte(`{"output":{"state":"succeeded","patch":"","evidence":[],"usage":{"input_tokens":1,"output_tokens":1,"usd":0.5,"measured":true,"estimated":true},"transcript":"`+c.text+`"}}`), 0o600)
		data := t.TempDir()
		got := ""
		ctx, done := trace.Watch(t.Context(), data, "J-1", 14, nil, func(action, _ string, _ any) error { got = action; return nil })
		o, err := (Sandbox{P: p}).Run(ctx, ports.Run{Image: "i", Source: t.TempDir(), Role: "writer", Command: []string{"true"},
			Plan: smallPlan, Limits: contract.Limits{CPU: 1, MemoryMB: 64, TimeoutS: 20}})
		done()
		if got != c.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if err == nil && !o.Usage.Estimated {
			t.Error(name, "the estimate is lost")
		}
		if kept := len(trace.Transcripts(data, "J-1")) == 1; kept != (c.want == "transcript.kept") {
			t.Errorf("%s: kept %v", name, kept)
		}
	}
}

// An external sandbox may also hand over the limits of its provider. A mistake in them fails no job.
func TestAProgramHandsOverLimits(t *testing.T) {
	for limits, want := range map[string]int{
		`[{"provider":"Ours","window":"day","used":0.5}]`:            1,
		`[{"provider":"Ours","window":"day","used":5}]`:              0,
		`[{"provider":"Ours","window":"day","reset":"next Friday"}]`: 0,
		`"none"`: 0,
	} {
		p, _ := parse(t, `cat > in; case "$1" in start) echo '{"output":{"handle":"h"}}';; *) cat answer;; esac`, map[string]any{})
		os.WriteFile(filepath.Join(p.Dir, "answer"), []byte(`{"output":{"state":"succeeded","patch":"","evidence":[],"usage":{"input_tokens":1,"output_tokens":1,"usd":0.5,"measured":true},"provider_limits":`+limits+`}}`), 0o600)
		data := t.TempDir()
		ctx, done := trace.Watch(t.Context(), data, "J-1", 0, nil, func(string, string, any) error { return nil })
		o, err := (Sandbox{P: p}).Run(ctx, ports.Run{Image: "i", Source: t.TempDir(), Role: "writer", Command: []string{"true"},
			Plan: smallPlan, Limits: contract.Limits{CPU: 1, MemoryMB: 64, TimeoutS: 20}})
		done()
		if got, _ := quota.Newest(data, time.Now()); err != nil || o.ExitCode != 0 || len(got) != want {
			t.Errorf("%s: %v %+v %+v", limits, err, o, got)
		}
	}
}
