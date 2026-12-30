package sandbox

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestQuietWorker(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		limit  int
		want   string // the start of the error, or empty
	}{
		"silent":            {"exec sleep 2", 1, "the worker printed nothing for 1 seconds"},
		"silent after work": {"echo step >&2; exec sleep 2", 1, "the worker printed nothing for 1 seconds"},
		"prints":            {"for i in 1 2 3 4 5 6 7 8 9 10; do echo step >&2; sleep 0.2; done", 1, ""},
		"off":               {"exec sleep 2", 0, ""},
		"ends soon":         {"exit 0", 60, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", "cat >/dev/null; "+c.script)
			cmd.WaitDelay = 5 * time.Second
			_, err := exchange(ctx, cancel, cmd, ports.Run{Source: t.TempDir(), Limits: contract.Limits{TimeoutS: 60, QuietS: c.limit}})
			if c.want == "" && err != nil {
				t.Error("stopped:", err)
			}
			if c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want)) {
				t.Errorf("%v, want %q", err, c.want)
			}
		})
	}
	if got := span(300); got != "5 minutes" {
		t.Error(got)
	}
}

// Another end of the run keeps its own reason.
func TestQuietIsNotTheReasonOfAnotherEnd(t *testing.T) {
	ctx, stop := context.WithCancelCause(t.Context())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop(context.DeadlineExceeded)
	p := &pulse{from: time.Now()}
	if p.guard(ctx, cancel, time.Nanosecond)() {
		t.Error("the guard says that it stopped a run that was over")
	}
}
