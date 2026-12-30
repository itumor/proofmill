package router

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// unhurriedly runs f with the real pauses and limits, on a clock that jumps as soon as everybody waits.
func unhurriedly(t *testing.T, f func(t *testing.T)) {
	wait, look, poll, begin, end, away := recoverWait, drainLook, ciPoll, ciBegin, ciEnd, forgeEnd
	defer func() { recoverWait, drainLook, ciPoll, ciBegin, ciEnd, forgeEnd = wait, look, poll, begin, end, away }()
	recoverWait, drainLook, ciPoll, ciBegin, ciEnd, forgeEnd = 10*time.Second, time.Second, 10*time.Second, 30*time.Second, 30*time.Minute, time.Hour
	synctest.Test(t, f)
}

var err503 = errors.New("GET /pulls/1: 503 Service Unavailable")

// The forge is away for as many answers as there are tries, and then the CI is red. The writer still gets all its tries.
func TestAnOutageLeavesTheTriesToTheWriter(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 3, err: err503}, ci: []string{"failed", "failed", "failed", "passed"}, writes: []string{"a\n", "b\n", "c\n", "d\n"}}
		p.start(t)
		if r := p.run(t.Context(), t); r.State != "opened" || len(p.fed) != 4 {
			t.Fatalf("%s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
		}
		if got := p.tries(t); len(got) != 3 || got[0].Step != "checks" {
			t.Errorf("only repairs use tries: %+v", got)
		}
		if p.count(t, "forge.away") != 1 || p.count(t, "forge.back") != 1 {
			t.Error("the log does not say once that the forge was away and came back")
		}
	})
}

// The next run finds the work of the one before, with all tries, and opens no second request.
func TestAForgeThatStaysAwayEndsTheJob(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 1000, err: err503}, ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n"}}
		p.start(t)
		begin := time.Now()
		r := p.run(t.Context(), t)
		if took := time.Since(begin); r.State != "failed" || took < time.Hour || took > time.Hour+2*time.Minute {
			t.Fatalf("%s after %s: %s", r.State, took, r.Reason)
		}
		if !strings.Contains(r.Reason, "503") || !strings.Contains(r.Reason, "the next run goes on") || strings.Contains(r.Reason, "no try is left") {
			t.Error("the reason:", r.Reason)
		}
		if len(p.fed) != 1 || len(p.tries(t)) != 0 {
			t.Fatalf("%d runs of the writer, tries %+v", len(p.fed), p.tries(t))
		}
		p.state = step{}
		if r := p.run(t.Context(), t); r.State != "opened" || len(p.fed) != 2 || len(p.heads) != 2 {
			t.Errorf("the next run: %s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
		}
	})
}

// late is a forge that hangs for a while, and whose CI needs some time when it is back.
type late struct {
	*plant
	t    *testing.T
	back time.Time
	seen int
}

func (l *late) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	if time.Now().Before(l.back) {
		time.Sleep(2 * time.Minute)
		return ports.RequestState{}, errors.New(`Get "https://forge/pulls/1": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`)
	}
	if l.seen++; l.seen == 2 {
		recs, err := l.log.Records()
		if err != nil {
			l.t.Fatal(err)
		}
		last := ""
		for _, r := range recs {
			if strings.HasPrefix(r.Action, "forge.") {
				last = r.Action
			}
		}
		if last != "forge.back" {
			l.t.Error("the forge is back, and the log does not say so")
		}
	}
	st, err := l.plant.State(ctx, repo, id)
	if time.Since(l.back) < 20*time.Minute {
		st.CI = "pending"
	}
	return st, err
}

// The CI stands still too while the forge is away, so that time is not a part of its half hour.
func TestAnOutageIsNoTimeOfTheCI(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n"}}
		p.start(t)
		r := p.router(t)
		r.forge = &late{plant: p, t: t, back: time.Now().Add(50 * time.Minute)}
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "opened" || len(p.fed) != 2 {
			t.Errorf("%s: %s, %d runs of the writer", got.State, got.Reason, len(p.fed))
		}
	})
}

// flickers is a forge that is away again when the next run looks for the request a second time.
type flickers struct {
	*late
	finds int
}

func (f *flickers) Find(ctx context.Context, repo, base, branch string) (ports.Request, error) {
	if f.finds++; f.finds > 1 && f.finds < 6 {
		return ports.Request{}, err503
	}
	return f.late.Find(ctx, repo, base, branch)
}

// The run after an outage meets the next one. It still leaves the tries to the writer.
func TestTheNextRunWaitsToo(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 1000, err: err503}, ci: []string{"failed", "failed", "failed", "passed"}, writes: []string{"a\n", "b\n", "c\n", "d\n"}}
		p.start(t)
		if r := p.run(t.Context(), t); r.State != "failed" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		p.state = step{}
		r := p.router(t)
		r.forge = &flickers{late: &late{plant: p, t: t, back: time.Now().Add(5 * time.Minute)}}
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "opened" || len(p.fed) != 4 || len(p.tries(t)) != 3 {
			t.Errorf("%s: %s, %d runs of the writer, tries %+v", got.State, got.Reason, len(p.fed), p.tries(t))
		}
	})
}

// With recover 0 the first error ends the job, as it always did.
func TestWithoutTriesNobodyWaits(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 1, err: err503}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 0}}}
		p.start(t)
		if r := p.run(t.Context(), t); r.State != "failed" || !strings.Contains(r.Reason, "cannot be read") || p.count(t, "forge.away") != 0 {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
	})
}

func TestAStoppedJobDoesNotWaitForTheForge(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 1000, err: err503}}
		p.start(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		begin := time.Now()
		if r := p.run(ctx, t); r.State != "failed" || time.Since(begin) != 10*time.Minute {
			t.Errorf("%s after %s: %s", r.State, time.Since(begin), r.Reason)
		}
	})
}

// Only silence is an outage. What the forge or git says about the request is an answer.
func TestWhatIsAnOutage(t *testing.T) {
	for text, want := range map[string]bool{
		"GET /pulls/1: 500 Internal Server Error":                                                                         true,
		"GET /pulls/1: 503 Service Unavailable":                                                                           true,
		"GET /pulls/1: 408 Request Timeout":                                                                               true,
		"GET /pulls/1: 429 Too Many Requests":                                                                             true,
		"GET /pulls/1: 403 Forbidden You have exceeded a secondary rate limit":                                            true,
		`Get "https://forge/pulls/1": dial tcp 127.0.0.1:1: connect: connection refused`:                                  true,
		`Get "https://forge/pulls/1": dial tcp: lookup forge: no such host`:                                               true,
		`Get "https://forge/pulls/1": context deadline exceeded (Client.Timeout exceeded)`:                                true,
		`Get "https://forge/pulls/1": EOF`:                                                                                true,
		"git ls-remote: fatal: unable to access 'https://forge/a.git/': The requested URL returned error: 503":            true,
		"git ls-remote: fatal: unable to access 'https://forge/a.git/': Could not resolve host: forge":                    true,
		"GET /pulls/1: the answer is not the expected JSON: invalid character '<'":                                        true,
		"git: exit status 128: fatal: unable to access 'https://forge/a.git/': Operation too slow. Less than 1 bytes/sec": true,
		"git push: fatal: the remote end hung up unexpectedly":                                                            true,

		"GET /pulls/1: 401 Unauthorized":                                 false,
		"GET /pulls/1: 403 Forbidden":                                    false,
		"PUT /pulls/1: 409 Conflict":                                     false,
		"POST /pulls: 422 Unprocessable Entity 500 is no number":         false,
		"git push: ! [rejected] main (fetch first)":                      false,
		"git push: ! [remote rejected] main (pre-receive hook declined)": false,
		"git: exit status 1: ! [remote rejected] a -> b (pre-receive hook declined) error: failed to push some refs to 'https://forge/o/session-timeout.git'": false,
		"git: exit status 1: remote: check timed out ! [remote rejected] a -> b (hook declined)":                                                              false,
		"POST /pulls: 422 Unprocessable Entity a request exists for fix-timeout: rate limit":                                                                  false,
		"PUT /repos/o/session-timeout/pulls/1/merge: 409 Conflict":                                                                                            false,
		"GET /repos/o/session-timeout/pulls/1: 418 I'm a teapot":                                                                                              false,
		"write job.json: no space left on device":                                                                                                             false,
	} {
		if away(t.Context(), errors.New(text)) != want {
			t.Errorf("%s: an outage is %v", text, !want)
		}
	}
	if away(t.Context(), fmt.Errorf("503: %w", ports.ErrNotFound)) || away(t.Context(), ports.Final(err503)) {
		t.Error("an answer counts as an outage")
	}
}
