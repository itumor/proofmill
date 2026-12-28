package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func script(t *testing.T, body string) []string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "p.sh")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"/bin/sh", p}
}

func TestCall(t *testing.T) {
	t.Setenv("PROOFMILL_FAKE", "not-for-providers")
	in := map[string]string{"handle": "h"}
	for name, c := range map[string]struct{ body, want string }{
		"good":             {`in=$(cat); [ "$1" = status ] && case "$in" in *'"idempotency_key":"k"'*) echo '{"output":{"state":"running"}}';; esac`, ""},
		"no credentials":   {`[ -z "$PROOFMILL_FAKE" ] && echo '{"output":{"state":"running"}}'`, ""},
		"breaks contract":  {`echo '{"output":{"state":"maybe"}}'`, "broke the contract"},
		"no document":      {`echo hello`, "valid response"},
		"two documents":    {`echo '{"output":{"state":"running"}}{}'`, "more than one"},
		"fails":            {`echo boom >&2; exit 3`, "boom"},
		"hangs with child": {`sleep 30 & sleep 30`, "deadline"},
	} {
		var out struct{ State string }
		start := time.Now()
		err := Call(context.Background(), script(t, c.body), "sandbox", "status", "k", 1500*time.Millisecond, in, &out)
		if c.want == "" && (err != nil || out.State != "running") {
			t.Errorf("%s: %v, %+v", name, err, out)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
		if time.Since(start) > 10*time.Second {
			t.Errorf("%s: the timeout did not stop it", name)
		}
	}
	if err := Call(context.Background(), script(t, "exit 10"), "sandbox", "status", "k", time.Second, in, nil); !errors.Is(err, ErrRetry) {
		t.Error("exit 10:", err)
	}
	if err := Call(context.Background(), script(t, ""), "sandbox", "status", "k", time.Second, map[string]string{"handle": "h", "token": "x"}, nil); err == nil || !strings.Contains(err.Error(), "refusing to send") {
		t.Error("extra field left the router:", err)
	}
}
