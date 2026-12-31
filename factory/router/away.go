package router

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

// forgeEnd is how long a job with open requests waits for a forge that is away, each time anew.
var forgeEnd = time.Hour

var errAway = errors.New("the forge was away")

// Like the errors of hopeless, these arrive as text. A status decides alone, because the words behind it may come
// from a branch, a file or a hook. Whatever else a forge or git says is an answer, and does not wait.
// ponytail: an outage with another text costs some tries, as an error of any other step. Add it here when that matters.
var (
	status = regexp.MustCompile(`: ([1-5]\d\d) |(?:answered with status|returned error:) ([1-5]\d\d)\b`)
	answer = regexp.MustCompile(`(?i)\[(remote )?rejected\]|no space left on device`)
	silent = regexp.MustCompile(`(?i)connection (refused|reset|timed out)|operation (timed out|too slow)|broken pipe|no such host|could not resolve|(failed|couldn't|could not) (to )?connect|` +
		`no route to host|network is (unreachable|down)|(i/o|handshake|client\.) ?timeout|timeout was reached|deadline exceeded|hung up unexpectedly|\bEOF$|early EOF|server closed|empty reply|not the expected JSON`)
)

// away reports whether err says that the forge is away or busy, and nothing about the request.
func away(ctx context.Context, err error) bool {
	if err == nil || !mayPass(ctx, err) {
		return false
	}
	text := err.Error()
	if m := status.FindStringSubmatch(text); m != nil {
		code := m[1] + m[2]
		return code[0] == '5' || code == "408" || code == "429" || code == "403" && slower.MatchString(text)
	}
	return !answer.MatchString(text) && (silent.MatchString(text) || slower.MatchString(text))
}

// outage is the time in which one step waits for the forge.
type outage struct{ since time.Time }

// waits says whether an outage in this step has its own limit. Before the requests are open the job has nothing to
// wait for, so it ends soon and the next run opens them. A project without tries wants the first error to end the job.
func (j *job) waits(step string) bool {
	open := j.public || j.box != nil && len(j.res.Requests) == len(j.box.Units)
	return open && (step == "request" || step == "conflict") && j.cfg.Tries(j.route) > 0
}

// wait takes the result of a step. When the forge is away, it pauses and says that the step has to run again.
// That uses no try, because the tries belong to the writer. Else bad is the result.
func (o *outage) wait(ctx context.Context, j *job, step string, err error) (again bool, bad error) {
	if !j.waits(step) || ctx.Err() != nil || errors.As(err, new(drain)) {
		return false, err
	}
	if !away(ctx, err) {
		if o.since.IsZero() {
			return false, err
		}
		j.away += time.Since(o.since)
		o.since = time.Time{}
		return false, errors.Join(err, j.record("forge.back", j.res.Ticket, map[string]any{"step": step}))
	}
	if o.since.IsZero() {
		o.since = time.Now()
		if bad := j.record("forge.away", j.res.Ticket, map[string]any{"step": step, "cause": j.withheld(err.Error()), "until": o.since.Add(forgeEnd).UTC().Format(time.RFC3339)}); bad != nil {
			return false, errors.Join(err, bad)
		}
	}
	waited := time.Since(o.since)
	if waited >= forgeEnd { // final, or an attempt around this one would wait again
		return false, ports.Final(fmt.Errorf("%w (%w for %.0f minutes; the work is kept, and the next run goes on with it)", err, errAway, forgeEnd.Minutes()))
	}
	j.rest()
	if !j.nap(ctx, ciPause(waited)) {
		return false, err
	}
	if why := j.draining(); why != nil { // the work is kept, and the next run waits again
		return false, errors.Join(err, drain{why})
	}
	return true, nil
}
