package cli

import (
	"context"
	"fmt"
	"os"
	"time"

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
	var last time.Time
	return context.WithValue(ctx, signKey{}, func() {
		if !last.IsZero() && time.Since(last) < signEvery {
			return
		}
		last = time.Now() // also when it fails: the next try is soon enough
		if err := store(); err != nil {
			fmt.Fprintln(os.Stderr, "the sign of life cannot be stored:", err)
		}
	})
}

// sign gives a sign of life. Only a loop that does the work of the run calls it, one at a time and never from a
// goroutine beside it. Without signing it does nothing.
func sign(ctx context.Context) {
	if give, ok := ctx.Value(signKey{}).(func()); ok {
		give()
	}
}

// await waits for the end of jobs beside the tickets, which can take as long as a ticket. It gives signs of life
// meanwhile, but not for an orchestrator that did not start.
func await(ctx context.Context, done <-chan struct{}, started bool) {
	for {
		select {
		case <-done:
			return
		case <-time.After(glance):
		}
		if started {
			sign(ctx)
		}
	}
}
