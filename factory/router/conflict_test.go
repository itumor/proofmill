package router

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

func (p *plant) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// push is a commit of somebody else on a branch of the forge.
func (p *plant) push(t *testing.T, branch, file, text string) {
	t.Helper()
	src := filepath.Join(p.dir, "src")
	p.git(t, src, "fetch", "-q", p.repo, branch)
	p.git(t, src, "checkout", "-q", "--detach", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(src, file), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git(t, src, "add", "-A")
	p.git(t, src, "commit", "-q", "-m", "somebody else")
	p.git(t, src, "push", "-q", p.repo, "HEAD:refs/heads/"+branch)
}

// merges is a forge that merges as git does.
func (p *plant) merges() bool {
	return exec.Command("git", "-C", p.repo, "merge-tree", "--write-tree", "main", "proofmill/T-1").Run() != nil
}

// behind is a forge that calls each request behind its base a conflict.
func (p *plant) behind() bool {
	return exec.Command("git", "-C", p.repo, "merge-base", "--is-ancestor", "main", "proofmill/T-1").Run() != nil
}

func (p *plant) file(t *testing.T, name string) string {
	t.Helper()
	return p.git(t, p.repo, "show", "proofmill/T-1:"+name)
}

func (p *plant) conflicts(t *testing.T) (out []string, last Conflict) {
	t.Helper()
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if what, ok := strings.CutPrefix(r.Action, "conflict."); ok {
			out, last = append(out, what), Conflict{}
			if err := json.Unmarshal(r.Detail, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out, last
}

func clashing(t *testing.T, p *plant) *plant {
	t.Helper()
	p.solves = true
	if p.clash == nil {
		p.clash = p.merges
	}
	p.start(t)
	p.cfg.Features["audit"] = config.Feature{On: true}
	if p.then == nil {
		p.then = func() { p.push(t, "main", "x", "theirs\n") }
	}
	return p
}

var mark = strings.Repeat("<", markSize) + " this change\n"

func TestAConflictDuringARun(t *testing.T) {
	const both = "ours\ntheirs\n"
	heading := func(n int) string { return "Heading\n" + strings.Repeat("=", n) + "\n" }
	says := func(attribute string) func(*plant) { // what the repo says about x
		return func(p *plant) { p.push(t, "main", ".gitattributes", "x "+attribute+"\n") }
	}
	for name, c := range map[string]struct {
		p       plant
		prepare func(*plant)
		seen    string // the records
		runs    int    // of the writer
		tries   int
		file    string // x on the branch at the end
		reason  string
	}{
		"the writer solves it": {p: plant{writes: []string{"ours\n", both}}, seen: "found solved", runs: 2, tries: 1, file: both},
		"git solves it alone": {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) {
			p.clash, p.then = p.behind, func() { p.push(t, "main", "y", "more\n") }
		}, seen: "found solved", runs: 1, tries: 1, file: "ours\n"},
		"a mark stays, then not": {p: plant{writes: []string{"ours\n", mark + both, both}}, seen: "found solved", runs: 3, tries: 2, file: both},
		"a mark stays for ever": {p: plant{writes: []string{"ours\n", mark + both}}, seen: "found kept", runs: 4, tries: 3, file: "ours\n",
			reason: "the writer left a conflict mark in x (no try is left, 3 of 3 are used)"},
		"a middle mark alone":      {p: plant{writes: []string{"ours\n", "ours\n" + strings.Repeat("=", markSize) + "\r\ntheirs\n", both}}, seen: "found solved", runs: 3, tries: 2, file: both},
		"a heading is no mark":     {p: plant{writes: []string{"ours\n", "Heading\n=======\n"}}, seen: "found solved", runs: 2, tries: 1, file: "Heading\n=======\n"},
		"a mark of the usual size": {p: plant{writes: []string{"ours\n", "<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> main\n", both}}, seen: "found solved", runs: 3, tries: 2, file: both},
		"a text about marks stays": {p: plant{writes: []string{"<<<<<<< HEAD\nours\n", "<<<<<<< HEAD\n" + both}}, seen: "found solved", runs: 2, tries: 1, file: "<<<<<<< HEAD\n" + both},
		"somebody else pushed": {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) {
			p.then = func() { p.push(t, "main", "x", "theirs\n"); p.push(t, "proofmill/T-1", "z", "a person\n") }
		}, seen: "kept", runs: 1, file: "ours\n", reason: "somebody else pushed"},
		"somebody else pushes while the writer works": {p: plant{writes: []string{"ours\n", both}}, prepare: func(p *plant) {
			p.talk = func(context.Context) {
				if len(p.fed) == 2 {
					p.push(t, "proofmill/T-1", "z", "a person\n")
				}
			}
		}, seen: "found kept", runs: 2, tries: 1, file: "ours\n", reason: "somebody else pushed"},
		"no try is left": {p: plant{writes: []string{"ours\n", both}}, prepare: func(p *plant) {
			p.cfg.Limits = config.Limits{"repair_rounds": 0}
		}, seen: "found kept", runs: 1, file: "ours\n", reason: "no try is left"},
		"the base moves again": {p: plant{writes: []string{"ours\n", both, "ours\nchanged\n"}}, prepare: func(p *plant) {
			p.talk = func(context.Context) {
				if len(p.fed) == 2 {
					p.push(t, "main", "x", "changed\n")
				}
			}
		}, seen: "found solved found solved", runs: 3, tries: 2, file: "ours\nchanged\n"},
		"the checks refuse the result": {p: plant{writes: []string{"ours\n", both}}, prepare: func(p *plant) {
			p.talk = func(context.Context) {
				if len(p.fed) == 2 {
					p.refused = "it does not build"
				}
			}
		}, seen: "found kept", runs: 4, tries: 3, file: "ours\n", reason: "it does not build"},
		"the class of the change rises": {p: plant{writes: []string{"ours\n", "DROP TABLE users;\n"}}, seen: "found kept", runs: 4, tries: 3, file: "ours\n", reason: "belongs to class"},
		"the base holds the change already": {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) {
			p.clash, p.then = p.behind, func() { p.push(t, "main", "x", "ours\n") }
		}, seen: "found kept", runs: 1, tries: 1, file: "ours\n", reason: "holds this change already"},
		"no text": {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) {
			p.writes, p.then = []string{"a\x00b"}, func() { p.push(t, "main", "x", "c\x00d") }
		}, seen: "found kept", runs: 1, tries: 1, file: "a\x00b", reason: "not a text file"},
		"the forge is not done with its own comparison": {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) {
			p.clash, p.then = func() bool { return true }, func() {}
		}, runs: 1, file: "ours\n"},
		// Git keeps one side of these and leaves no mark, so the writer would not know of the other one.
		"no text for git: -merge":       {p: plant{writes: []string{"ours\n"}}, prepare: says("-merge"), seen: "found kept", runs: 1, tries: 1, file: "ours\n", reason: "keeps only one"},
		"no text for git: binary":       {p: plant{writes: []string{"ours\n"}}, prepare: says("binary"), seen: "found kept", runs: 1, tries: 1, file: "ours\n", reason: "keeps only one"},
		"no text for git: merge=binary": {p: plant{writes: []string{"ours\n"}}, prepare: says("merge=binary"), seen: "found kept", runs: 1, tries: 1, file: "ours\n", reason: "keeps only one"},
		"control: merge=union":          {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) { says("merge=union")(p); p.clash = p.behind }, seen: "found solved", runs: 1, tries: 1, file: both},
		"control: another mark size":    {p: plant{writes: []string{"ours\n", both}}, prepare: says("conflict-marker-size=7"), seen: "found solved", runs: 2, tries: 1, file: both},
		"a heading as long as a mark": {p: plant{writes: []string{"ours\n" + heading(23), both + heading(23)}}, prepare: func(p *plant) {
			p.then = func() { p.push(t, "main", "x", "theirs\n"+heading(23)) }
		}, seen: "found solved", runs: 2, tries: 1, file: both + heading(23)},
		"control: a heading, and a mark stays": {p: plant{writes: []string{"ours\n" + heading(23), both + heading(23) + strings.Repeat("=", 24) + "\n", both + heading(23)}}, prepare: func(p *plant) {
			p.then = func() { p.push(t, "main", "x", "theirs\n"+heading(23)) }
		}, seen: "found solved", runs: 3, tries: 2, file: both + heading(23)},
		"another target": {p: plant{writes: []string{"ours\n", both}, target: "release"}, seen: "kept", runs: 1, file: "ours\n", reason: "another target branch"},
		"another target while the writer works": {p: plant{writes: []string{"ours\n", both}, target: "main"}, prepare: func(p *plant) {
			p.talk = func(context.Context) {
				if len(p.fed) == 2 {
					p.target = "release"
				}
			}
		}, seen: "found kept", runs: 2, tries: 1, file: "ours\n", reason: "another target branch"},
		"control: the same target": {p: plant{writes: []string{"ours\n", both}, target: "main"}, seen: "found solved", runs: 2, tries: 1, file: both},
		"switched off":             {p: plant{writes: []string{"ours\n"}}, prepare: func(p *plant) { p.solves = false }, runs: 1, file: "ours\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &c.p
			p.cfg = &config.Config{}
			clashing(t, p)
			if c.prepare != nil {
				c.prepare(p)
			}
			before := ""
			then := p.then
			p.then = func() { before = p.head(); then() }
			r := p.run(t.Context(), t)
			seen, last := p.conflicts(t)
			if r.State != "opened" || strings.Join(seen, " ") != c.seen || len(p.fed) != c.runs || len(p.tries(t)) != c.tries || !strings.Contains(r.Reason, c.reason) || (r.Reason == "") != (c.reason == "") {
				t.Errorf("%s: %q, records %q, %d runs, %+v", r.State, r.Reason, seen, len(p.fed), p.tries(t))
			}
			if got := p.git(t, p.repo, "show", "proofmill/T-1:x"); got != strings.TrimSpace(c.file) {
				t.Errorf("x is %q", got)
			}
			if c.reason != "" && last.Reason == "" {
				t.Errorf("the record does not say why: %+v", last)
			}
			if len(seen) > 0 && seen[len(seen)-1] == "solved" {
				parents := strings.Fields(p.git(t, p.repo, "log", "-1", "--format=%P", "proofmill/T-1"))
				if len(parents) != 2 || parents[1] != p.git(t, p.repo, "rev-parse", "main") || last.Commit != p.head() || len(last.Files) == 0 != (last.By == "git") {
					t.Errorf("no merge of the newest base: %v, %+v", parents, last)
				}
			}
			p.git(t, p.repo, "merge-base", "--is-ancestor", before, "proofmill/T-1") // nothing was forced
		})
	}
}

// A person changes a switch while a job waits for the forge.
func TestASwitchDuringARun(t *testing.T) {
	for name, c := range map[string]struct {
		auto, off bool
		seen      string
	}{
		"nobody changes it":            {false, false, "found solved"},
		"auto mode turns it on too":    {true, false, "found solved"},
		"turned off counts at once":    {false, true, ""},
		"auto mode off counts as well": {true, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &plant{writes: []string{"ours\n", "ours\ntheirs\n"}, cfg: &config.Config{}}
			clashing(t, p)
			route := config.Route{ResolveConflicts: !c.auto, AutoMode: c.auto}
			route.To.Repos = []string{"a/app"}
			p.cfg.Routes = []config.Route{{}, route}
			r := p.router(t)
			r.route, r.data = route, filepath.Join(p.dir, p.cfg.Folder(1))
			var now atomic.Pointer[config.Config]
			now.Store(p.cfg)
			r.Newest = now.Load
			clash := p.then
			p.then = func() {
				if c.off {
					next := *p.cfg
					next.Routes = slices.Clone(next.Routes)
					next.Routes[1].ResolveConflicts, next.Routes[1].AutoMode = false, false
					now.Store(&next)
				}
				clash()
			}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if seen, _ := p.conflicts(t); r.Results()[0].State != "opened" || strings.Join(seen, " ") != c.seen {
				t.Errorf("%+v, records %q", r.Results()[0], seen)
			}
		})
	}
}

// The writer sees the files in conflict and nothing else.
func TestTheWriterGetsOnlyTheConflict(t *testing.T) {
	p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}})
	b := &watched{builder: builder{plant: p}}
	r := p.router(t)
	r.writer = b
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if len(b.files) != 2 || !slices.Equal(b.files[1], []string{"x"}) || !strings.Contains(b.x, "ours\n"+strings.Repeat("=", markSize)+"\ntheirs\n") {
		t.Errorf("%q, %q", b.files, b.x)
	}
	if !strings.Contains(p.fed[1], "x: both sides changed it") {
		t.Error(p.fed[1])
	}
}

// A run that is killed while the writer solves the conflict goes on, and gets no new tries.
func TestAConflictGoesOnAfterARestart(t *testing.T) {
	t.Run("killed", func(t *testing.T) {
		t.Parallel()
		p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}})
		ctx, cancel := context.WithCancel(t.Context())
		p.kill, p.killAt = cancel, 2
		if r := p.run(ctx, t); r.State != "failed" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		l := &leases{}
		p.killAt, p.scheduler = 0, l
		r := p.run(t.Context(), t)
		seen, _ := p.conflicts(t)
		if tries := p.tries(t); r.State != "opened" || r.Reason != "" || len(tries) != 2 || tries[1].Try != 2 || seen[len(seen)-1] != "solved" || l.taken != 1 || l.held != 0 {
			t.Errorf("%s: %s, %q, %+v, %+v", r.State, r.Reason, seen, tries, l)
		}
	})
	t.Run("no push", func(t *testing.T) {
		t.Parallel()
		// The merge is stored, and the forge takes no push. A later run pushes the same commit.
		p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}})
		hook := filepath.Join(p.repo, "hooks", "pre-receive")
		p.talk = func(context.Context) {
			if len(p.fed) == 2 {
				os.MkdirAll(filepath.Dir(hook), 0o700)
				os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700)
			}
		}
		if r := p.run(t.Context(), t); r.State != "failed" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		os.Remove(hook)
		r := p.run(t.Context(), t)
		if seen, _ := p.conflicts(t); r.State != "opened" || len(p.fed) != 2 || strings.Join(seen, " ") != "found solved" || p.file(t, "x") != "ours\ntheirs" {
			t.Errorf("%s: %s, %q, %d runs", r.State, r.Reason, seen, len(p.fed))
		}
	})
	t.Run("no push, and somebody else", func(t *testing.T) {
		t.Parallel()
		// The same, and somebody else pushed in between.
		p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}})
		hook := filepath.Join(p.repo, "hooks", "pre-receive")
		p.talk = func(context.Context) {
			if len(p.fed) == 2 {
				os.MkdirAll(filepath.Dir(hook), 0o700)
				os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700)
			}
		}
		p.run(t.Context(), t)
		os.Remove(hook)
		p.push(t, "proofmill/T-1", "z", "a person\n")
		theirs := p.head()
		r := p.run(t.Context(), t)
		if seen, _ := p.conflicts(t); r.State != "opened" || !strings.Contains(r.Reason, "somebody else pushed") || strings.Join(seen, " ") != "found kept" || p.head() != theirs {
			t.Errorf("%s: %s, %q", r.State, r.Reason, seen)
		}
	})
}

// mend is what a round does with open requests. The state is what the last look wrote.
func (p *plant) mend(ctx context.Context, t *testing.T) []Result {
	t.Helper()
	s, _ := p.State(ctx, "", "")
	if _, err := p.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": s.State, "conflict": s.Conflict}); err != nil {
		t.Fatal(err)
	}
	r := p.router(t)
	if err := r.Mend(ctx, func() (func(), bool) { return func() {}, true }); err != nil {
		t.Fatal(err)
	}
	return r.Results()
}

// Another request was merged long after the job.
func TestAConflictOfAnOpenRequest(t *testing.T) {
	open := func(t *testing.T, writes ...string) *plant {
		t.Helper()
		p := clashing(t, &plant{writes: append([]string{"ours\n"}, writes...), then: func() {}})
		if r := p.run(t.Context(), t); r.State != "opened" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		if got := p.mend(t.Context(), t); len(got) != 0 {
			t.Fatalf("control: there is no conflict: %+v", got)
		}
		p.push(t, "main", "x", "theirs\n")
		return p
	}
	files := func(t *testing.T, p *plant) int {
		left, _ := filepath.Glob(filepath.Join(p.dir, "route", "tickets", "*.open"))
		out, _ := filepath.Glob(filepath.Join(p.dir, "route", "tickets", "*.outbox*"))
		if len(out) > 0 {
			t.Errorf("the finished work stays: %q", out)
		}
		return len(left)
	}

	t.Run("solved, and again", func(t *testing.T) {
		t.Parallel()
		l := &leases{}
		p := open(t, "ours\ntheirs\n")
		p.scheduler = l
		got := p.mend(t.Context(), t)
		if seen, _ := p.conflicts(t); len(got) != 1 || got[0].State != "opened" || got[0].Reason != "" || strings.Join(seen, " ") != "found solved" || p.file(t, "x") != "ours\ntheirs" || l.taken != 1 || l.held != 0 {
			t.Errorf("%+v, %q, %+v", got, seen, l)
		}
		if got := p.mend(t.Context(), t); len(got) != 0 || files(t, p) != 1 {
			t.Errorf("solved, and it runs again: %+v", got)
		}
		p.push(t, "main", "x", "changed\n") // the tries of the job go on
		p.writes = []string{"ours\nchanged\n"}
		if got := p.mend(t.Context(), t); len(got) != 1 || p.tries(t)[1].Try != 2 || p.file(t, "x") != "ours\nchanged" {
			t.Errorf("%+v, %+v", got, p.tries(t))
		}
		p.closed = true
		if got := p.mend(t.Context(), t); len(got) != 0 || files(t, p) != 0 {
			t.Errorf("the request is closed: %+v, %d files", got, files(t, p))
		}
	})
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		p := open(t, mark) // a person goes on, and nobody asks the writer again
		got := p.mend(t.Context(), t)
		runs := len(p.fed)
		if len(got) != 1 || got[0].State != "opened" || !strings.Contains(got[0].Reason, "3 of 3") || p.file(t, "x") != "ours" {
			t.Errorf("%+v", got)
		}
		if got := p.mend(t.Context(), t); len(got) != 0 || len(p.fed) != runs {
			t.Errorf("a person goes on, and the factory does too: %+v", got)
		}
	})
	t.Run("killed", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n") // killed in the middle
		ctx, cancel := context.WithCancel(t.Context())
		p.kill, p.killAt = cancel, 2
		if got := p.mend(ctx, t); len(got) != 1 || got[0].State != "failed" {
			t.Errorf("%+v", got)
		}
		p.killAt = 0
		if got := p.mend(t.Context(), t); len(got) != 1 || got[0].State != "opened" || p.tries(t)[1].Try != 2 || p.file(t, "x") != "ours\ntheirs" {
			t.Errorf("%+v, %+v", got, p.tries(t))
		}
	})
	t.Run("the writer breaks", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		p.build, p.exit = step{n: 1000, err: errors.New("breaks")}, 1
		var last []Result
		for range 5 {
			if got := p.mend(t.Context(), t); len(got) > 0 {
				last = got
			}
		}
		if seen, _ := p.conflicts(t); len(p.fed) != 4 || len(p.tries(t)) != 3 || seen[len(seen)-1] != "kept" || !strings.Contains(last[0].Reason, "no try is left") {
			t.Errorf("%d runs, %+v, %q, %+v", len(p.fed), p.tries(t), seen, last)
		}
	})
	t.Run("the writer breaks once", func(t *testing.T) { // the control
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		p.build, p.exit, p.writes = step{n: 1, err: errors.New("breaks")}, 1, []string{"", "ours\ntheirs\n"}
		if got := p.mend(t.Context(), t); len(got) != 1 || got[0].State != "opened" || got[0].Reason != "" || p.file(t, "x") != "ours\ntheirs" {
			t.Errorf("%+v", got)
		}
	})
	t.Run("killed in each repair", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		p.refused = "it does not build"
		for range 5 {
			ctx, cancel := context.WithCancel(t.Context())
			p.kill, p.killAt = cancel, len(p.fed)+3 // one run solves, the next one repairs
			p.mend(ctx, t)
			cancel()
		}
		if seen, _ := p.conflicts(t); len(p.fed) > 5 || len(p.tries(t)) != 3 || seen[len(seen)-1] != "kept" {
			t.Errorf("%d runs, %+v, %q", len(p.fed), p.tries(t), seen)
		}
	})
	t.Run("the base has nothing new", func(t *testing.T) {
		t.Parallel()
		p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}, then: func() {}})
		p.run(t.Context(), t)
		p.clash = func() bool { return true } // whatever the forge says
		for range 3 {
			if got := p.mend(t.Context(), t); len(got) != 0 {
				t.Errorf("there is nothing to solve: %+v", got)
			}
		}
		p.push(t, "main", "x", "theirs\n")
		if got := p.mend(t.Context(), t); len(got) != 1 || p.file(t, "x") != "ours\ntheirs" {
			t.Errorf("control: now there is: %+v", got)
		}
		if got := p.mend(t.Context(), t); len(got) != 0 {
			t.Errorf("solved, and it runs again: %+v", got)
		}
	})
	t.Run("another target", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		before := p.head()
		p.target = "release"
		got := p.mend(t.Context(), t)
		if seen, _ := p.conflicts(t); len(got) != 1 || !strings.Contains(got[0].Reason, "another target branch") || strings.Join(seen, " ") != "kept" || p.head() != before || len(p.fed) != 1 {
			t.Errorf("%+v, %q", got, seen)
		}
		if got := p.mend(t.Context(), t); len(got) != 0 {
			t.Errorf("a person goes on, and the factory does too: %+v", got)
		}
	})
	t.Run("another target before the push", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"release", "main"} { // the second one is the control
			p := open(t, "ours\ntheirs\n")
			before := p.head()
			hook := filepath.Join(p.repo, "hooks", "pre-receive")
			if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700), os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700)); err != nil {
				t.Fatal(err)
			}
			if got := p.mend(t.Context(), t); len(got) != 1 || got[0].State != "failed" {
				t.Fatalf("control: the forge takes no push: %+v", got)
			}
			os.Remove(hook)
			p.target = target
			p.mend(t.Context(), t)
			if pushed := p.head() != before; pushed != (target == "main") || len(p.fed) != 2 {
				t.Errorf("into %s: pushed %v, %d runs", target, pushed, len(p.fed))
			}
		}
	})
	t.Run("killed, then closed", func(t *testing.T) {
		t.Parallel()
		for _, newer := range []bool{false, true} { // the second one is the control
			p := open(t, "ours\ntheirs\n")
			ctx, cancel := context.WithCancel(t.Context())
			p.kill, p.killAt = cancel, 2
			p.mend(ctx, t)
			left := func() []string {
				all, _ := filepath.Glob(filepath.Join(p.dir, "route", "tickets", "*.outbox*"))
				return all
			}
			if len(left()) != 1 {
				t.Fatalf("control: the kill leaves no work: %q", left())
			}
			if newer { // a newer text of the ticket was worked on since, and its request is not open yet
				file := filepath.Join(left()[0], "job.json")
				var b box
				if raw, err := os.ReadFile(file); err != nil || json.Unmarshal(raw, &b) != nil {
					t.Fatal(err)
				}
				b.Print = "newer"
				if err := ledger.Replace(file, b); err != nil {
					t.Fatal(err)
				}
			}
			p.killAt, p.closed = 0, true
			p.mend(t.Context(), t)
			if (len(left()) == 1) != newer {
				t.Errorf("newer work %v: %q", newer, left())
			}
		}
	})
	t.Run("another policy", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		p.gates = &no{}
		if got := p.mend(t.Context(), t); len(got) != 1 || got[0].State != "opened" || !strings.Contains(got[0].Reason, "a person said no") || len(p.fed) != 1 {
			t.Errorf("a policy that changed: %+v", got)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		if got := p.mend(t.Context(), t); len(got) != 1 { // the control, which also writes what the last look saw
			t.Fatalf("%+v", got)
		}
		p.push(t, "main", "x", "changed\n")
		before, runs := p.head(), len(p.fed)
		p.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": "open", "conflict": true})
		r := p.router(t)
		if err := r.Mend(t.Context(), func() (func(), bool) { return nil, false }); err != nil || len(r.Results()) != 0 || p.head() != before || len(p.fed) != runs || files(t, p) != 1 {
			t.Errorf("a stop holds nothing: %v, %+v", err, r.Results())
		}
	})
	t.Run("switched off", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n")
		p.solves = false
		if got := p.mend(t.Context(), t); len(got) != 0 || len(p.fed) != 1 {
			t.Errorf("switched off: %+v", got)
		}
		if files(t, p) != 1 { // or a switch that is turned on later finds no open request
			t.Error("the open request is forgotten")
		}
		p.closed = true
		if p.mend(t.Context(), t); files(t, p) != 0 {
			t.Error("the request is closed, and its patch stays on the disk")
		}
	})
	t.Run("money", func(t *testing.T) {
		t.Parallel()
		p := open(t, "ours\ntheirs\n") // more than a run may cost
		p.usd, p.cfg = 2, &config.Config{Features: p.cfg.Features, Limits: config.Limits{"usd_per_run": 1}}
		if got := p.mend(t.Context(), t); len(got) != 1 || got[0].State != "failed" || !strings.Contains(got[0].Reason, "usd_per_run") || p.file(t, "x") != "ours" {
			t.Errorf("the money: %+v", got)
		}
	})
}

// watched remembers which files each run of the writer got.
type watched struct {
	builder
	files [][]string
	x     string
}

func (w *watched) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	var got []string
	filepath.WalkDir(r.Source, func(path string, d fs.DirEntry, err error) error {
		if d != nil && d.Name() == ".git" {
			return fs.SkipDir
		}
		if name, _ := filepath.Rel(r.Source, path); d != nil && !d.IsDir() {
			got = append(got, name)
		}
		return err
	})
	w.files = append(w.files, got)
	b, _ := os.ReadFile(filepath.Join(r.Source, "x"))
	w.x = string(b)
	return w.builder.Run(ctx, r)
}

// asks remembers whom the gates were told that the ticket comes from.
type asks struct {
	yes
	people []string
}

func (a *asks) Approved(ctx context.Context, t contract.Ticket, p contract.Plan) (ports.Decision, error) {
	who := "nobody"
	if t.Origin != nil {
		who = strings.Join(t.Origin.People, " ")
	}
	a.people = append(a.people, who)
	return a.yes.Approved(ctx, t, p)
}

// Without the origin a request never merges by itself after a later run.
func TestFinishedWorkKeepsTheOriginOfItsTicket(t *testing.T) {
	origin := &contract.Origin{People: []string{"ann", "bob"}}
	t.Run("a conflict later", func(t *testing.T) {
		t.Parallel()
		a := &asks{}
		p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}, then: func() {}, gates: a, origin: origin})
		p.run(t.Context(), t)
		p.push(t, "main", "x", "theirs\n")
		if got := p.mend(t.Context(), t); len(got) != 1 || got[0].Reason != "" || strings.Join(a.people, ", ") != "ann bob, ann bob" {
			t.Errorf("%+v, asked for %q", got, a.people)
		}
	})
	t.Run("a push that failed", func(t *testing.T) {
		t.Parallel()
		a := &asks{}
		p := clashing(t, &plant{writes: []string{"ours\n"}, then: func() {}, gates: a, origin: origin})
		hook := filepath.Join(p.repo, "hooks", "pre-receive")
		if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700), os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700)); err != nil {
			t.Fatal(err)
		}
		if r := p.run(t.Context(), t); r.State != "failed" {
			t.Fatalf("control: the push has to fail: %+v", r)
		}
		os.Remove(hook)
		if r := p.run(t.Context(), t); r.State != "opened" || strings.Join(a.people, ", ") != "ann bob, ann bob" {
			t.Errorf("%+v, asked for %q", r, a.people)
		}
	})
}

// Conflicts are solved beside the tickets, so a ticket can start again while its request has one.
func TestATicketHasOneJobAtATime(t *testing.T) {
	p := clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n"}, then: func() {}})
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	p.push(t, "main", "x", "theirs\n")
	if _, err := p.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": "open", "conflict": true}); err != nil {
		t.Fatal(err)
	}
	r := p.router(t)
	places := 0
	mend := func() []Result {
		t.Helper()
		if err := r.Mend(t.Context(), func() (func(), bool) { places++; return func() { places-- }, true }); err != nil || places != 0 {
			t.Fatalf("%v, %d places are not free again", err, places)
		}
		return r.Results()
	}
	job := r.ticket("T-1")
	job.Lock()
	if got := mend(); len(got) != 0 || len(p.fed) != 1 {
		t.Errorf("a second job of the ticket: %+v", got)
	}
	job.Unlock()
	r.sore = map[string]bool{"T-1": true}
	if got := mend(); len(got) != 0 {
		t.Errorf("it failed in this run already: %+v", got)
	}
	r.sore = nil
	if got := mend(); len(got) != 1 || got[0].State != "opened" || len(p.fed) != 2 {
		t.Errorf("nobody works on it: %+v", got)
	}
}
