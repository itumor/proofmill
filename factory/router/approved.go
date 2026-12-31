package router

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
)

// approval returns the stored work of a request when a review approved it for the ticket and the plan of this
// job, or nil. It comes from the disk, so it also counts after a restart.
func (j *job) approval(ctx context.Context, b *box, i int) *boxUnit {
	u := b.Units[i]
	reviews := slices.DeleteFunc(slices.Clone(u.Evidence), func(e contract.Evidence) bool { return e.Name != "review" })
	if len(reviews) == 0 || slices.ContainsFunc(reviews, func(e contract.Evidence) bool { return e.Result != "passed" }) ||
		j.edited || ledger.Print(b.Plan) != ledger.Print(j.plan) {
		return nil
	}
	// A job that only solves a conflict did not read the ticket again. A tracker that does not answer proves no change.
	if r, ok := j.Intake.(ports.TextReader); ok {
		if now, err := r.TextNow(ctx, b.Ticket); err == nil && now != contract.TextHash(b.Ticket.Title, b.Ticket.Body) {
			return nil
		}
	}
	return &u
}

// standing says what is still approved of the work of u, whose conflict is solved and whose patch is staged in its
// clone. It returns nil when no approval counts: then the review judges the change as a whole.
func (j *job) standing(ctx context.Context, u *unit) (*ports.Approved, error) {
	if u.merging == nil || u.approval == nil {
		return nil, nil
	}
	was, ok1 := touched(u.approval.Patch)
	now, ok2 := touched(u.patch)
	if !ok1 || !ok2 {
		return nil, nil
	}
	conflict := slices.Clone(u.merging.Files)
	files := slices.Concat(conflict, slices.Collect(maps.Keys(was)), slices.Collect(maps.Keys(now)))
	slices.Sort(files)
	files = slices.Compact(files)
	for _, f := range conflict {
		delete(was, f)
		delete(now, f)
	}
	if !maps.Equal(was, now) {
		return nil, nil
	}
	a := &ports.Approved{Patch: u.approval.Patch, Conflict: conflict}
	for _, e := range u.approval.Evidence {
		if e.Name == "review" && e.Log != "" {
			a.Findings += e.Log + "\n"
		}
	}
	var err error
	if a.Different, err = patch.Git(ctx, u.clone, nil, nil, append([]string{"--literal-pathspecs", "diff", "--cached", "--text", "--no-renames", "--no-ext-diff", "--no-textconv",
		u.merging.Head, "--"}, files...)...); err != nil {
		return nil, err
	}
	if u.approval.base() != "" { // else nobody knows where the approved change began
		if a.Target, err = names(ctx, u.clone, u.approval.base(), u.merging.Base); err != nil {
			return nil, err
		}
		a.Target = slices.DeleteFunc(a.Target, func(f string) bool {
			return slices.Contains(files, f) || slices.ContainsFunc(u.hidden, func(s scenario) bool { return s.path == f })
		})
	}
	return a, nil
}

// touched returns what a patch of patch.Diff does to each file: the lines that it adds and removes, without their
// numbers and the lines around them. ok is false when it cannot be read.
func touched(p []byte) (files map[string]string, ok bool) {
	files = map[string]string{}
	var file string
	var text strings.Builder
	const (
		head = iota
		lines
		binary
	)
	at, kept := head, false // kept: the last line of the patch is a part of text
	end := func() {
		if file != "" {
			files[file] = text.String()
		}
		text.Reset()
	}
	for line := range bytes.Lines(p) {
		l := string(line)
		if both, is := strings.CutPrefix(l, "diff --git "); is { // no line of a file begins like this, because each has a sign before it
			end()
			if file = twice(strings.TrimSuffix(both, "\n")); file == "" {
				return nil, false
			}
			at, kept = head, false
			continue
		}
		switch {
		case file == "":
			return nil, false
		case at == binary:
			kept = true
		case strings.HasPrefix(l, "@@ "):
			at, kept = lines, false
		case at == head && strings.HasPrefix(l, "GIT binary patch"):
			at, kept = binary, true
		case at == head:
			kept = strings.Contains(l, " mode ") && !strings.HasPrefix(l, "--- ") && !strings.HasPrefix(l, "+++ ")
		case l[0] != '\\': // that line says that the one before it has no line end
			kept = l[0] == '+' || l[0] == '-'
		}
		if kept {
			text.WriteString(l)
		}
	}
	end()
	return files, true
}

// twice reads the name of a file out of "a/x b/x", or returns "".
func twice(both string) string {
	half := len(both) / 2
	if len(both)%2 == 0 || both[half] != ' ' {
		return ""
	}
	was, now := both[:half], both[half+1:]
	if strings.HasPrefix(now, `"`) { // git writes unusual names like Go
		var err1, err2 error
		was, err1 = strconv.Unquote(was)
		now, err2 = strconv.Unquote(now)
		if errors.Join(err1, err2) != nil {
			return ""
		}
	}
	name, ok := strings.CutPrefix(now, "b/")
	if !ok || was != "a/"+name {
		return ""
	}
	return name
}

// doubts is the comment about the findings that a second review did not share, or "". commit is the solved conflict.
func doubts(evidence []contract.Evidence, commit string) string {
	var list strings.Builder
	for _, e := range evidence {
		if e.Name != "review" {
			continue
		}
		for l := range strings.Lines(e.Log) {
			if one, ok := strings.CutSuffix(strings.TrimSpace(l), ports.Doubted); ok {
				list.WriteString(one + "\n")
			}
		}
	}
	if list.Len() == 0 {
		return ""
	}
	return "A merge conflict was solved with the commit " + commit + ". After that, a review called these places wrong, although they were approved before " +
		"and did not change. A second review did not agree, so they count as minor and hold nothing back:\n\n" + Fence(list.String())
}

const noteText = "the comment on the request"

// remark writes the comments that wait in the stored work of unit i on its request. store keeps what is left after
// each one. away says why one still waits, which is no error: the next look tries again.
func (r *Router) remark(ctx context.Context, b *box, i int, id string, store func() error) (away, err error) {
	u := &b.Units[i]
	for len(u.Notes) > 0 {
		n, ok := r.forge.(ports.Noter)
		if !ok {
			u.Notes = nil
			return nil, store()
		}
		detail := map[string]any{"repo": u.Repo, "request": id}
		kind := patch.FindSecret([]byte(u.Notes[0]), r.known())
		bad := error(nil)
		if kind == "" {
			bad = r.scan.Texts(ctx, outgoing.Target{}, outgoing.Text{What: noteText, Text: u.Notes[0]})
		}
		switch found := outgoing.Is(bad); {
		case kind != "":
			detail["withheld"] = "it contains a " + kind
		case found != nil:
			detail["withheld"] = "gitleaks finds a secret: " + found.List()
		case bad != nil:
			return bad, nil
		default:
			if bad := n.Note(ctx, u.Repo, id, u.Notes[0]); bad != nil {
				return bad, nil
			}
		}
		if u.Notes = u.Notes[1:]; len(u.Notes) == 0 {
			u.Notes = nil
		}
		if err := errors.Join(store(), r.record("review.note", b.Ticket.Key, detail)); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// remark is that of the router for a job. The log says when a comment has to wait.
func (j *job) remark(ctx context.Context, b *box, i int, id string) error {
	away, err := j.Router.remark(ctx, b, i, id, func() error { return j.store(b) })
	if away != nil {
		return j.record("review.note", j.ticket.Key, map[string]any{"repo": b.Units[i].Repo, "request": id, "waits": j.withheld(away.Error())})
	}
	return err
}

// recall writes the comments of open requests that no job writes any more. file holds b, as it was in raw. start is
// that of Mend, and goOn is false when it said no.
func (r *Router) recall(ctx context.Context, start func() (func(), bool), file string, raw []byte, b *box, open func(repo string) bool) (goOn bool, err error) {
	if !slices.ContainsFunc(b.Units, func(u boxUnit) bool { return len(u.Notes) > 0 && open(u.Repo) }) {
		return true, nil
	}
	end, ok := start() // before the ticket is taken, as in Mend
	if !ok {
		return false, nil
	}
	defer end()
	mine := r.ticket(b.Ticket.Key)
	if !mine.TryLock() {
		return true, nil // a job of this ticket works right now
	}
	defer mine.Unlock()
	if now, err := os.ReadFile(file); err != nil || !bytes.Equal(now, raw) {
		return true, nil // such a job has just ended, so the next look decides
	}
	for i, u := range b.Units {
		if len(u.Notes) == 0 || !open(u.Repo) {
			continue
		}
		q, err := r.forge.Find(ctx, u.Repo, u.Base, branchOf(b.Ticket.Key))
		if err != nil {
			continue // the look tells about a forge that does not answer
		}
		if _, err := r.remark(ctx, b, i, q.ID, func() error { return ledger.Replace(file, b) }); err != nil {
			return true, err
		}
	}
	return true, nil
}

// sameText reports whether two readings of a ticket ask for the same.
func sameText(a, b contract.Ticket) bool {
	return a.Key == b.Key && contract.TextHash(a.Title, a.Body) == contract.TextHash(b.Title, b.Body)
}
