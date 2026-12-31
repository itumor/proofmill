package router

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// drainedMove is a request whose CI is red while the base has moved. The run is drained in the step at, by its
// number among the runs of the writer and the checks of all runs.
type drainedMove struct {
	*moved
	at   int
	got  []string    // x, as each run of the writer found it
	stop atomic.Bool // the job looks at it beside its step
}

func (d *drainedMove) step() {
	if len(d.order)+1 == d.at {
		d.stop.Store(true)
	}
}

func (d *drainedMove) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	d.step()
	x, err := os.ReadFile(filepath.Join(r.Source, "x"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // the first writer makes it
		return ports.Outcome{}, err
	}
	d.got = append(d.got, string(x))
	return d.moved.Run(ctx, r)
}

func (d *drainedMove) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	d.step()
	return d.moved.Check(ctx, in)
}

func (d *drainedMove) once(t *testing.T, at int) Result {
	t.Helper()
	d.at = at
	d.stop.Store(false)
	r := d.router(t)
	r.writer, r.checks, r.Drain = d, []ports.Check{d}, func() error {
		if d.stop.Load() {
			return errDrained
		}
		return nil
	}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

// The files with the newest base in them are no work of a writer. A drain before the repair keeps nothing of
// them, or they would be pushed as the repair, and it gives the try back.
func TestADrainBeforeTheRepairOnTheNewestBase(t *testing.T) {
	d := &drainedMove{moved: redCI(t, another(t))}
	if s := d.kept(t, d.once(t, 3)); s != nil {
		t.Fatalf("it kept %+v", s)
	}
	old := d.head()
	r := d.once(t, 0)
	if want := []string{"writer", "passed", "failed", "failed", "writer", "passed"}; r.State != "opened" || !slices.Equal(d.order, want) {
		t.Fatalf("%s: %s, the order is %q, want %q", r.State, r.Reason, d.order, want)
	}
	for _, try := range d.tries(t) {
		if try.Try != 1 {
			t.Errorf("a try has the number %d, although the drain gave the first one back", try.Try)
		}
	}
	d.follows(t, old)
}

// A repair that a writer finished before the drain is not paid again, whatever happened to the base since.
func TestAKeptRepairGoesOnTheNewestBase(t *testing.T) {
	for name, c := range map[string]struct {
		rounds float64
		since  func(*drainedMove, *testing.T)
		alone  bool // the repair stays on the old base
	}{
		"which is the same":        {3, func(*drainedMove, *testing.T) {}, false},
		"which moved again":        {3, func(d *drainedMove, t *testing.T) { d.push(t, "main", "z", "again\n") }, false},
		"after the last try":       {1, func(*drainedMove, *testing.T) {}, false},
		"which is in conflict now": {3, func(d *drainedMove, t *testing.T) { d.push(t, "main", "x", "theirs\n") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := &drainedMove{moved: redCI(t, another(t))}
			d.cfg.Limits, d.solves = config.Limits{"repair_rounds": c.rounds}, true
			if s := d.kept(t, d.once(t, 4)); s == nil || len(s.Units) != 1 {
				t.Fatalf("it kept %+v", s)
			}
			old := d.head()
			c.since(d, t)
			r := d.once(t, 0)
			if want := []string{"writer", "passed", "failed", "writer", "passed"}; r.State != "opened" || !slices.Equal(d.order, want) || len(d.tries(t)) != 1 {
				t.Fatalf("%s: %s, the order is %q, want %q, tries %+v", r.State, r.Reason, d.order, want, d.tries(t))
			}
			if n := d.count(t, "round"); n != 3 { // the first change, the look at the newest base and the repair
				t.Errorf("%d rounds are in the log", n)
			}
			if !c.alone {
				d.follows(t, old)
			} else if p := d.git(t, d.repo, "log", "-1", "--format=%P", "proofmill/T-1"); p != old || d.file(t, "x") != "two" {
				t.Errorf("the parents are %q, x is %q", p, d.file(t, "x"))
			}
		})
	}
}

// A repair with a possible secret is not stored. The next writer goes on from the change of the request on the
// newest base, and not from that base alone.
func TestARepairThatIsNotStoredBeginsFromTheJoinedFiles(t *testing.T) {
	d := &drainedMove{moved: redCI(t, another(t))}
	d.writes = []string{"one\n", "AKIA" + "ABCDEFGHIJKLMNOP\n", "two\n"}
	if s := d.kept(t, d.once(t, 4)); s == nil || len(s.Units) != 1 || !s.Units[0].Lost {
		t.Fatalf("it kept %+v", s)
	}
	old := d.head()
	if r := d.once(t, 0); r.State != "opened" || len(d.got) != 3 || d.got[2] != "one\n" || !slices.Contains(d.sources[2], "y") {
		t.Fatalf("%s: %s, the writers found %q and %q", r.State, r.Reason, d.got, d.sources)
	}
	d.follows(t, old)
}
