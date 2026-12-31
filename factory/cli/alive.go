package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
)

// alive is the health check of Compose and of the chart.
func alive(data string) error {
	why, err := control.Alive(data)
	if err != nil {
		return fmt.Errorf("the factory is not alive: %w", err)
	}
	fmt.Println("alive:", why)
	return nil
}

// signEvery is how often a run stores a sign of life at most.
var signEvery = time.Minute

type signKey struct{}

// signing gives the loops of a run a way to say that they still turn, see sign.
func signing(ctx context.Context, store func() error) context.Context {
	var mu sync.Mutex // several projects can work at the same time
	var last time.Time
	return context.WithValue(ctx, signKey{}, func() {
		mu.Lock()
		defer mu.Unlock()
		if !last.IsZero() && time.Since(last) < signEvery {
			return
		}
		last = time.Now() // also when it fails: the next try is soon enough
		if err := store(); err != nil {
			fmt.Fprintln(os.Stderr, "the sign of life cannot be stored:", err)
		}
	})
}

// sign gives a sign of life. Only a loop that does the work of the run calls it, never a
// goroutine beside it. When projects work side by side, each has a loop of its own, see side.signing. Without signing it does nothing.
func sign(ctx context.Context) {
	if give, ok := ctx.Value(signKey{}).(func()); ok {
		give()
	}
}

// await waits for the end of jobs beside the tickets, which can take as long as a ticket. Meanwhile it gives signs of
// life, but only while the jobs move: when moved saw nothing for longer than quiet, they hang, and the signs end. It
// also gives none for an orchestrator that did not start.
func await(ctx context.Context, done <-chan struct{}, started bool, quiet time.Duration, moved func() bool) {
	for last := time.Now(); ; {
		select {
		case <-done:
			return
		case <-time.After(glance):
		}
		if moved() {
			last = time.Now()
		}
		if started && time.Since(last) <= quiet {
			sign(ctx)
		}
	}
}

// longestQuiet is how long a job that works can go without a record in the log. One step is a worker, a check, or a
// wait of at most an hour for the CI or the forge. It is twice that, because some checks run one after the other.
func longestQuiet(c *config.Config) time.Duration {
	return 2 * max(time.Hour, time.Duration(max(c.Limit("worker_minutes"), c.Limit("check_minutes")))*time.Minute)
}

// moves returns a function that says whether a job of who wrote to the log since the last call. What the panel, the
// settings or the test of a lesson write does not count, because it goes on when the jobs hang.
func moves(log *audit.Log, who string) func() bool {
	seen, _ := log.Checkpoint()
	return func() bool {
		now, _ := log.Checkpoint()
		if now == seen {
			return false
		}
		before := seen
		recs, err := log.Records()
		if err != nil {
			return false // the next look tries again
		}
		seen = now
		if len(recs) == 0 {
			return true // without the feature audit, the log is in memory and only this run writes to it
		}
		return slices.ContainsFunc(recs, func(r audit.Record) bool {
			return r.Seq > before && r.Seq <= now && r.Actor == who && r.Job != "" && !strings.HasPrefix(r.Job, "learn:")
		})
	}
}
