package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/waittest"
)

// write is a commit of somebody else through the API of the forge.
func (s *server) write(t *testing.T, repo, branch, file, text string) {
	t.Helper()
	at := "/repos/factory/" + repo + "/contents/" + file
	var old struct{ SHA string }
	method, in := "POST", map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "somebody else", "branch": branch}
	if s.api(t, "GET", at+"?ref="+url.QueryEscape(branch), nil, &old) == 200 {
		method, in["sha"] = "PUT", old.SHA
	}
	if c := s.api(t, method, at, in, nil); c/100 != 2 {
		t.Fatal("write", file, c)
	}
}

func (s *server) read(t *testing.T, repo, branch, file string) string {
	t.Helper()
	var f struct{ Content string }
	if c := s.api(t, "GET", "/repos/factory/"+repo+"/contents/"+file+"?ref="+url.QueryEscape(branch), nil, &f); c != 200 {
		return ""
	}
	b, _ := base64.StdEncoding.DecodeString(f.Content)
	return string(b)
}

type tangle struct {
	*job
	t    *testing.T
	repo string
}

func (g *tangle) wait(what string, cond func() bool) {
	g.t.Helper()
	k := keeping{job: g.job, t: g.t, repo: g.repo}
	k.until(what, cond)
}

// request returns the head of the request of a job and whether the forge can merge it.
func (g *tangle) request(key string) (number int, head string, fits bool) {
	g.t.Helper()
	var all []struct {
		Number    int
		Mergeable bool
		Head      struct{ Ref, SHA string }
	}
	if c := g.s.api(g.t, "GET", "/repos/factory/"+g.repo+"/pulls?state=open", nil, &all); c != 200 {
		g.t.Fatal("pulls:", c)
	}
	for _, p := range all {
		if p.Head.Ref == "proofmill/"+key {
			return p.Number, p.Head.SHA, p.Mergeable
		}
	}
	g.t.Fatalf("%s has no open request", key)
	return
}

// records returns what the log says about the conflicts of a job, and the last of these records.
func (g *tangle) records(key string) (all string, last router.Conflict) {
	g.t.Helper()
	recs, err := audit.Read(audit.File(filepath.Join(g.dir, "data")))
	if err != nil {
		g.t.Fatal(err)
	}
	for _, r := range recs {
		if what, ok := strings.CutPrefix(r.Action, "conflict."); ok && r.Job == key {
			all, last = strings.TrimSpace(all+" "+what), router.Conflict{}
			if err := json.Unmarshal(r.Detail, &last); err != nil {
				g.t.Fatal(err)
			}
		}
	}
	return all, last
}

func (g *tangle) count(what string) int {
	b, _ := os.ReadFile(filepath.Join(g.dir, "data", "audit.jsonl"))
	return bytes.Count(b, []byte(what))
}

func (g *tangle) factory() {
	g.t.Helper()
	if out, err := g.run("run"); err != nil {
		b, _ := os.ReadFile(filepath.Join(g.dir, "data", "audit.jsonl"))
		g.t.Fatalf("%v: %s\n%s", err, out, b[max(0, len(b)-4000):])
	}
}

// The first run opens a request. Then main changes the same line, and a later run solves the conflict,
// with the real binary, sandbox and forge.
func TestConflict(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)
	const (
		theirs = "#!/bin/sh\necho $(($1 + $2 + 0))\n"
		both   = "#!/bin/sh\necho $(($1 * $2 + 0))\n"
	)
	// The writer sees the whole repo for the change, and only times.sh for the conflict.
	worker := func(solve string) string {
		return "set -e\nif [ -e test.sh ]; then " + fix + "\nelse [ \"$(ls -A)\" = times.sh ] && grep -q '<<<<<<<' times.sh\n" + solve + "\nfi\n"
	}
	keepBoth := `printf '#!/bin/sh\necho $(($1 * $2 + 0))\n' > times.sh`
	open := func(t *testing.T, script, recover, more string) *tangle {
		t.Helper()
		t.Parallel()
		repo := "c" + random()[:8]
		s.newRepo(t, repo)
		g := &tangle{newJob(t, bin, s, repo, ticket, script, ""), t, repo}
		(&keeping{job: g.job, t: t}).level("  - from:", "  - recover: "+recover+"\n"+more+"    from:")
		return g
	}
	const on = "    resolve_conflicts: true\n"
	clash := func(g *tangle, text string) (head string) {
		g.t.Helper()
		s.write(g.t, g.repo, "main", "times.sh", text)
		g.wait("the forge sees the conflict", func() (stuck bool) {
			_, h, fits := g.request("T-1")
			head = h
			return !fits
		})
		return head
	}
	solved := func(g *tangle, key, before, text string) {
		g.t.Helper()
		_, last := g.records(key)
		g.wait("a request that fits", func() bool { _, _, fits := g.request(key); return fits })
		number, head, _ := g.request(key)
		var c struct{ Parents []struct{ SHA string } }
		var main struct{ Commit struct{ ID string } }
		s.api(g.t, "GET", "/repos/factory/"+g.repo+"/git/commits/"+head, nil, &c)
		s.api(g.t, "GET", "/repos/factory/"+g.repo+"/branches/main", nil, &main)
		if len(c.Parents) != 2 || c.Parents[0].SHA != before || c.Parents[1].SHA != main.Commit.ID || last.Commit != head {
			g.t.Errorf("%s is no merge of %s and the newest main %s: %+v, %+v", head, before, main.Commit.ID, c, last)
		}
		if got := s.read(g.t, g.repo, "proofmill/"+key, "times.sh"); got != text {
			g.t.Errorf("times.sh is %q", got)
		}
		if c := s.api(g.t, "POST", fmt.Sprintf("/repos/factory/%s/pulls/%d/merge", g.repo, number), map[string]string{"Do": "merge"}, nil); c != 200 {
			g.t.Error("the forge does not merge it:", c)
		}
	}

	t.Run("the writer solves it, and the CI runs again", func(t *testing.T) {
		g := open(t, worker(keepBoth), "3", on)
		s.write(t, g.repo, "main", ".gitea/workflows/ci.yml", "on: workflow_dispatch\njobs: {}\n") // so the factory waits for a CI
		stop, over := make(chan struct{}), make(chan struct{})
		go func() { // the CI: every new commit of the request passes
			defer close(over)
			done := map[string]bool{}
			for {
				var b struct{ Commit struct{ ID string } }
				if s.api(t, "GET", "/repos/factory/"+g.repo+"/branches/proofmill%2FT-1", nil, &b) == 200 && !done[b.Commit.ID] {
					done[b.Commit.ID] = true
					s.api(t, "POST", "/repos/factory/"+g.repo+"/statuses/"+b.Commit.ID, map[string]string{"state": "success", "context": "ci"}, nil)
				}
				select {
				case <-stop:
					return
				case <-time.After(500 * time.Millisecond):
				}
			}
		}()
		defer func() { close(stop); <-over }()
		g.factory()
		before := clash(g, theirs)
		tests := g.count(`"action":"round"`)
		g.factory()
		seen, last := g.records("T-1")
		if seen != "found solved" || last.By != "writer" || strings.Join(last.Files, " ") != "times.sh" || last.Try != 1 {
			t.Errorf("%q, %+v", seen, last)
		}
		if g.count(`"action":"round"`) != tests+1 || g.count(`"ci":"passed","head":"`+last.Commit+`"`) != 1 {
			t.Error("the checks or the CI did not run on the result")
		}
		solved(g, "T-1", before, both)
		g.factory()
		if again, _ := g.records("T-1"); again != seen {
			t.Errorf("merged, and there is more to do: %q", again)
		}
	})

	t.Run("git solves it alone", func(t *testing.T) {
		g := open(t, "set -e\nmv times.sh mul.sh\nsed -i 's/ + / * /' mul.sh\n", "3", on)
		b, _ := os.ReadFile(filepath.Join(g.dir, "tickets", "t.yaml"))
		os.WriteFile(filepath.Join(g.dir, "tickets", "t.yaml"), bytes.Replace(b, []byte("[times.sh]"), []byte("[times.sh, mul.sh]"), 1), 0o600)
		about := strings.Repeat("# This program works with two numbers.\n", 12)
		s.write(t, g.repo, "main", "times.sh", "#!/bin/sh\n"+about+"echo $(($1 + $2))\n")
		s.write(t, g.repo, "main", "test.sh", "#!/bin/sh\nf=times.sh\n[ ! -e mul.sh ] || f=mul.sh\n[ \"$(sh $f 3 4)\" = 12 ] && echo '3 times 4 is 12'\n")
		g.factory()
		clash(g, "#!/bin/sh\n# Somebody else wrote this line.\n"+about+"echo $(($1 + $2))\n")
		g.factory()
		seen, last := g.records("T-1")
		if seen != "found solved" || last.By != "git" || g.count(`"role":"writer"`) > 1 {
			t.Errorf("%q, %+v", seen, last)
		}
		if got := s.read(t, g.repo, "proofmill/T-1", "mul.sh"); !strings.Contains(got, "Somebody else") || !strings.Contains(got, "$1 * $2") {
			t.Errorf("mul.sh is %q", got)
		}
	})

	t.Run("the writer leaves a mark", func(t *testing.T) {
		g := open(t, worker("true"), "2", on)
		g.factory()
		before := clash(g, theirs)
		g.factory()
		seen, last := g.records("T-1")
		if _, head, _ := g.request("T-1"); seen != "found kept" || head != before || !strings.Contains(last.Reason, "conflict mark in times.sh") || !strings.Contains(last.Reason, "2 of 2") {
			t.Errorf("%q, %+v, %s", seen, last, head)
		}
		n := g.count(`"action":"recover"`)
		g.factory()
		if again, _ := g.records("T-1"); again != seen || g.count(`"action":"recover"`) != n {
			t.Errorf("a person goes on, and the factory does too: %q", again)
		}
	})

	t.Run("somebody else pushed", func(t *testing.T) {
		g := open(t, worker(keepBoth), "3", on)
		g.factory()
		s.write(t, g.repo, "proofmill/T-1", "note.txt", "a person\n")
		before := clash(g, theirs)
		g.factory()
		seen, last := g.records("T-1")
		if _, head, _ := g.request("T-1"); seen != "kept" || head != before || !strings.Contains(last.Reason, "somebody else pushed") {
			t.Errorf("%q, %+v, %s", seen, last, head)
		}
	})

	t.Run("no try is left", func(t *testing.T) {
		g := open(t, worker(keepBoth), "0", on)
		g.factory()
		before := clash(g, theirs)
		g.factory()
		seen, last := g.records("T-1")
		if _, head, _ := g.request("T-1"); seen != "found kept" || head != before || !strings.Contains(last.Reason, "no try is left") {
			t.Errorf("%q, %+v, %s", seen, last, head)
		}
	})

	t.Run("switched off", func(t *testing.T) {
		g := open(t, worker(keepBoth), "3", "")
		g.factory()
		before := clash(g, theirs)
		g.factory()
		seen, _ := g.records("T-1")
		if _, head, _ := g.request("T-1"); seen != "" || head != before {
			t.Errorf("%q, %s", seen, head)
		}
	})

	t.Run("killed in the middle", func(t *testing.T) {
		g := open(t, worker("sleep 10\n"+keepBoth), "3", on)
		g.factory()
		before := clash(g, theirs)
		cmd := g.command(t.Context(), "run")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		over := make(chan error, 1)
		go func() { over <- cmd.Wait() }()
		g.wait("the try is on disk", func() bool {
			all, _ := filepath.Glob(filepath.Join(g.dir, "data", "route-*", "tickets", "*.outbox", "job.json"))
			if len(all) != 1 {
				return false
			}
			b, _ := os.ReadFile(all[0])
			return bytes.Contains(b, []byte(`"Tries":1`))
		})
		cmd.Process.Kill()
		waittest.Receive(t, over, "the end of the killed run")
		g.factory()
		seen, last := g.records("T-1")
		if seen != "found found solved" || last.Try != 2 {
			t.Errorf("%q, %+v", seen, last)
		}
		solved(g, "T-1", before, both)
	})

	t.Run("main moves again", func(t *testing.T) {
		// It takes the line of main as it is, and multiplies.
		g := open(t, worker("sleep 10\n{ echo '#!/bin/sh'; sed -n '/^=\\{23\\}/,/^>\\{23\\}/p' times.sh | grep echo | sed 's/1 + /1 * /'; } > next\nmv next times.sh"), "3", on)
		g.factory()
		clash(g, theirs)
		cmd := g.command(t.Context(), "run")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		over := make(chan error, 1)
		go func() { over <- cmd.Wait() }()
		g.wait("the writer has the conflict", func() bool { return g.count(`"step":"conflict"`) == 1 })
		s.write(t, g.repo, "main", "times.sh", "#!/bin/sh\necho $(($1 + $2 + 0 + 0))\n")
		g.wait("the end of the run", func() bool { return len(over) == 1 })
		if seen, _ := g.records("T-1"); seen != "found solved found solved" { // the forge may need a moment to see the second one
			g.wait("the forge sees it", func() bool { _, _, fits := g.request("T-1"); return !fits })
			g.factory()
		}
		seen, last := g.records("T-1")
		if seen != "found solved found solved" || last.Try != 2 {
			t.Errorf("%q, %+v", seen, last)
		}
		solved(g, "T-1", last.Head, "#!/bin/sh\necho $(($1 * $2 + 0 + 0))\n")
	})

	t.Run("another request of the factory was merged", func(t *testing.T) {
		script := "if [ -e test.sh ]; then " + fix + "\n  if grep -q T-2 ../job/ticket.json; then sed -i 's/))/ + 0))/' times.sh; fi\nelse " + keepBoth + "\nfi\n"
		g := open(t, script, "3", on)
		(&keeping{job: g.job, t: t}).ticket("T-2")
		g.factory()
		number, _, _ := g.request("T-1")
		_, before, _ := g.request("T-2")
		if c := s.api(t, "POST", fmt.Sprintf("/repos/factory/%s/pulls/%d/merge", g.repo, number), map[string]string{"Do": "merge"}, nil); c != 200 {
			t.Fatal("merge:", c)
		}
		g.wait("the forge sees the conflict", func() bool { _, _, fits := g.request("T-2"); return !fits })
		g.factory()
		if seen, last := g.records("T-2"); seen != "found solved" || last.By != "writer" {
			t.Errorf("%q, %+v", seen, last)
		}
		solved(g, "T-2", before, both)
	})

}
