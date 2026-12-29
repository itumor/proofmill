package router

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

type localForge struct {
	ports.Forge
	url string
}

func (f localForge) Remote(string) (string, []string, []string)   { return f.url, nil, nil }
func (f localForge) Base(context.Context, string) (string, error) { return "main", nil }
func (f localForge) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}

type oneModel struct{ ports.Models }

func (oneModel) Worker(string) (ports.Worker, error) { return ports.Worker{Image: "i"}, nil }

// free plans without a model, so that only the worker can cost something.
type free struct{ moody }

func (f *free) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, _, err := f.moody.Plan(ctx, in)
	return p, contract.Usage{}, err
}

type failing struct {
	ports.Sandbox
	runs int
	err  error
}

func (b *failing) Run(context.Context, ports.Run) (ports.Outcome, error) {
	b.runs++
	return ports.Outcome{}, b.err
}

// Docker may be away for a whole night. That is no failure of the ticket, so the ticket still runs
// when Docker is back. A worker that fails counts, or it would cost money without end.
func TestAnOutageIsNoTry(t *testing.T) {
	for _, c := range []struct {
		err  error
		runs int
	}{{fmt.Errorf("%w: Docker is stopped", ports.ErrNotStarted), 6}, {errors.New("the worker broke"), 3}} {
		dir := filepath.Join(t.TempDir(), "route")
		log, err := audit.Open(filepath.Join(filepath.Dir(dir), "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		book, err := ledger.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		repo := filepath.Join(filepath.Dir(dir), "repo")
		for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "--allow-empty", "-m", "one"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
		}
		b := &failing{err: c.err}
		r := &Router{cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 0}}, log: log, actor: "test", Intake: &tickets{title: "one"}, planner: &free{}, gates: &person{yes: true},
			forge: localForge{url: "file://" + repo}, ledger: book, models: oneModel{}, writer: b}
		r.route.To.Repos = []string{"a/app"}
		for range 6 {
			r.Do(context.Background(), domain.Issue{Identifier: "1"})
		}
		if b.runs != c.runs {
			all := r.Results()
			t.Errorf("%v: %d runs, want %d: %+v", c.err, b.runs, c.runs, all[len(all)-1])
		}
	}
}
