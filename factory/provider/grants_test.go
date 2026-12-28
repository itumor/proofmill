package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, body string, settings map[string]any) (*Program, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.sh"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Parse(dir, "/bin/sh ./p.sh", settings)
	if err != nil {
		t.Fatal(err)
	}
	p.Poll = 20 * time.Millisecond
	return p, dir
}

func lines(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestOnlyGrantsReachTheProgram(t *testing.T) {
	t.Setenv("OURS", "never")
	t.Setenv("THEIRS", "gran"+"ted")
	p, dir := parse(t, `env > seen; cat >> seen; ls -A "$HOME" >> seen; echo '{"output":{"state":"running"}}'`,
		map[string]any{"on": true, "level": "strict", "env": map[string]any{"SCAN": "env:THEIRS"}})
	if err := p.Call(t.Context(), "sandbox", "status", "k", map[string]string{"handle": "h"}, nil); err != nil {
		t.Fatal(err)
	}
	seen := strings.Join(lines(t, filepath.Join(dir, "seen")), "\n")
	if !strings.Contains(seen, "SCAN=granted") || !strings.Contains(seen, `"level":"strict"`) {
		t.Error("a grant or a setting is missing:", seen)
	}
	if strings.Contains(seen, "never") || strings.Contains(seen, "THEIRS") || strings.Contains(seen, "HOME="+os.Getenv("HOME")+"\n") {
		t.Error("the program sees more than its grants:", seen)
	}
	for name, env := range map[string]any{
		"literal":  map[string]any{"SCAN": "granted"},
		"preload":  map[string]any{"LD_PRELOAD": "env:THEIRS"},
		"dyld":     map[string]any{"DYLD_INSERT_LIBRARIES": "env:THEIRS"},
		"path":     map[string]any{"PATH": "env:THEIRS"},
		"home":     map[string]any{"HOME": "env:THEIRS"},
		"bad name": map[string]any{"A=B": "env:THEIRS"},
		"unset":    map[string]any{"SCAN": "env:NOT_SET_ANYWHERE"},
		"list":     []any{"THEIRS"},
		"number":   map[string]any{"SCAN": 1.0},
	} {
		if _, err := Parse(".", "true", map[string]any{"env": env}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "granted") {
			t.Errorf("%s: the error shows the value: %v", name, err)
		}
	}
}

func TestASecretInTheAnswerIsRefused(t *testing.T) {
	t.Setenv("THEIRS", "gran"+"ted")
	for name, body := range map[string]string{
		"in the output":  `echo "{\"output\":{\"state\":\"failed\",\"error\":\"key $SCAN\"}}"`,
		"escaped":        `echo '{"output":{"state":"failed","error":"key \u0067ranted"}}'`,
		"in the error":   `echo "$SCAN" >&2; exit 1`,
		"no document":    `echo "$SCAN"`,
		"wrong contract": `echo "{\"output\":{\"state\":\"$SCAN\"}}"`,
	} {
		p, _ := parse(t, body, map[string]any{"env": map[string]any{"SCAN": "env:THEIRS"}})
		err := p.Call(t.Context(), "sandbox", "status", "k", map[string]string{"handle": "h"}, nil)
		if err == nil || strings.Contains(err.Error(), "granted") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRetriesKeepTheKey(t *testing.T) {
	p, dir := parse(t, `cat >> calls; echo >> calls; [ "$(wc -l < calls)" -ge 3 ] || exit 10; echo '{"output":{"handle":"h"}}'`, nil)
	if err := p.Call(t.Context(), "sandbox", "cancel", "one-key", map[string]string{"handle": "h"}, nil); err == nil || !strings.Contains(err.Error(), "broke the contract") {
		t.Error("the third answer was not used:", err)
	}
	calls := lines(t, filepath.Join(dir, "calls"))
	for _, c := range calls {
		var r struct {
			Key string `json:"idempotency_key"`
		}
		if json.Unmarshal([]byte(c), &r); r.Key != "one-key" {
			t.Error("another key:", c)
		}
	}
	if len(calls) != 3 {
		t.Errorf("%d calls, want 3", len(calls))
	}
}

// A job that takes too long, and one that a person stops, both end with cancel.
func TestAStoppedJobIsCancelled(t *testing.T) {
	body := `echo "$1" >> calls; case "$1" in start) echo '{"output":{"handle":"h"}}';; status) echo '{"output":{"state":"running"}}';; cancel) echo '{"output":{"state":"cancelled"}}';; esac`
	in := map[string]any{"handle": "h"}
	run := func(ctx context.Context, settings map[string]any) (string, error, []string) {
		p, dir := parse(t, body, settings)
		// The document for start is checked by the contract, so use a complete one.
		in = map[string]any{"source_archive": "/s.tar", "patch": "x", "packs": []string{}, "checks_ref": strings.Repeat("a", 40)}
		var out map[string]any
		state, err := p.Job(ctx, "deeper_checks", 0, in, &out)
		return state, err, lines(t, filepath.Join(dir, "calls"))
	}
	state, err, calls := run(t.Context(), map[string]any{"timeout_s": 1.0})
	if err == nil || state == "succeeded" || calls[len(calls)-1] != "cancel" {
		t.Errorf("timeout: %q %v %v", state, err, calls)
	}
	// A start that takes too long may have started the work. The same key gives the handle.
	slow := body
	body = strings.Replace(body, "start) ", `start) [ -f again ] || { touch again; sleep 30; }; `, 1)
	if _, err, calls := run(t.Context(), map[string]any{"call_timeout_s": 1.0}); err == nil || strings.Join(calls, " ") != "start start cancel" {
		t.Errorf("slow start: %v %v", err, calls)
	}
	body = slow
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if _, err, calls := run(ctx, nil); err == nil || calls[len(calls)-1] != "cancel" {
		t.Errorf("stopped: %v %v", err, calls)
	}
}

func TestTheSchedulerWaitsAndGivesLeasesBack(t *testing.T) {
	// Area b is taken at first. The program frees it at the third question.
	p, dir := parse(t, `in=$(cat); echo "$1" >> calls
case "$1" in
acquire) case "$in" in *'"area":"b"'*) echo b >> tries; [ "$(wc -l < tries)" -ge 3 ] || { echo '{"output":{"granted":false}}'; exit; };; esac
  echo '{"output":{"granted":true,"lease":"l"}}' ;;
release) echo '{"output":{"released":true}}' ;;
renew) echo '{"output":{"granted":true}}' ;;
esac`, nil)
	var recorded []string
	record := func(action, _ string, _ any) error { recorded = append(recorded, action); return nil }
	release, err := scheduler{p, record, time.Minute}.Acquire(t.Context(), "T-1", []string{"b", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lines(t, filepath.Join(dir, "calls")), " "); got != "acquire acquire acquire acquire" {
		t.Error("before release:", got)
	}
	release()
	release()
	if got := strings.Join(lines(t, filepath.Join(dir, "calls")), " "); strings.Count(got, "release") != 2 {
		t.Error("after release:", got, recorded)
	}
}
