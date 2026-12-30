package afterwards

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

const cleanupURL = "https://forge.example/a/b/pulls/"

// left is a repo whose forge has requests, and the log of the factory about them.
type left struct {
	*tree
	forge *telling
	log   *audit.Log
	file  string
}

func newLeft(t *testing.T) *left {
	t.Helper()
	x := newTree(t, map[string]string{"x": "base\n"})
	x.git("push", "-q", "origin", "main")
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := audit.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	return &left{tree: x, log: log, file: file, forge: &telling{fakeForge: &fakeForge{remotes: map[string]string{"a/b": x.bare}},
		landings: map[string]ports.Landing{}, found: map[string]ports.Request{}}}
}

// push makes a branch with one commit of the factory, and with one of somebody else for each of others.
func (l *left) push(branch string, others ...[]string) {
	l.t.Helper()
	l.git("checkout", "-qB", "work", "main")
	for _, env := range append([][]string{Identity()}, others...) {
		if _, err := git(l.t.Context(), l.work, env, nil, "commit", "-q", "--allow-empty", "-m", "work"); err != nil {
			l.t.Fatal(err)
		}
	}
	l.git("push", "-q", "origin", "HEAD:refs/heads/"+branch)
}

func (l *left) record(key, action string, detail any) {
	l.t.Helper()
	if _, err := l.log.Append("test", action, key, detail); err != nil {
		l.t.Fatal(err)
	}
}

func (l *left) opened(key, id string) {
	l.t.Helper()
	l.record(key, "plan", obj{"plan": obj{"changes": []obj{{"repo": "a/b", "files": []string{"x"}}}, "risk_class": "code"}})
	l.record(key, "job.opened", obj{"result": obj{"requests": []string{cleanupURL + id}}})
}

func (l *left) state(id, state string) { l.forge.landings["a/b "+id] = ports.Landing{State: state} }

func (l *left) list(f ports.Forge) (map[string]string, error) {
	l.t.Helper()
	r := config.Route{}
	r.To.Connection, r.To.Repos = "forge", []string{"a/b"}
	c := &config.Config{Routes: []config.Route{r}, Connections: map[string]config.Connection{"forge": {Type: "gitea", URL: "https://forge.example"}}}
	recs, err := audit.Read(l.file)
	if err != nil {
		l.t.Fatal(err)
	}
	before, err := git(l.t.Context(), l.bare, nil, nil, "for-each-ref")
	if err != nil {
		l.t.Fatal(err)
	}
	list, err := leftovers(l.t.Context(), c, recs, func(int) (ports.Forge, error) { return f, nil })
	if after, e := git(l.t.Context(), l.bare, nil, nil, "for-each-ref"); e != nil || after != before {
		l.t.Errorf("the forge changed: %v\n%s\nbefore\n%s", e, after, before)
	}
	out := map[string]string{}
	for _, x := range list {
		out[x.Branch] = x.Kept
	}
	return out, err
}

func person(role string) []string {
	return append(Identity(), "GIT_"+role+"_NAME=proofmill", "GIT_"+role+"_EMAIL=t@localhost")
}

func TestCleanupKeepsABranchWithACommitOfSomebodyElse(t *testing.T) {
	l := newLeft(t)
	for i, others := range [][][]string{nil, {person("AUTHOR")}, {person("COMMITTER")}, {person("AUTHOR"), Identity()}} {
		id := string(rune('1' + i))
		l.push("proofmill/T-"+id, others...)
		l.opened("T-"+id, id)
		l.state(id, "closed")
	}
	// The head that a ci record names is no proof that the factory made it.
	l.record("T-2", "ci", obj{"head": l.git("rev-parse", "work")})
	got, err := l.list(l.forge)
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	if got["proofmill/T-1"] != "" {
		t.Error("the branch of the factory alone is kept:", got)
	}
	for _, key := range []string{"T-2", "T-3", "T-4"} {
		if !strings.Contains(got["proofmill/"+key], "is by somebody else") {
			t.Errorf("%s is no kept branch: %q", key, got["proofmill/"+key])
		}
	}
}

// A person's commit that is on the base too is not lost with the branch.
func TestCleanupIgnoresCommitsOfTheBase(t *testing.T) {
	l := newLeft(t)
	l.push("proofmill/T-1")
	l.git("checkout", "-q", "main")
	l.commit("somebody else", map[string]string{"y": "new\n"})
	l.git("push", "-q", "origin", "main")
	l.git("checkout", "-q", "work")
	if _, err := git(t.Context(), l.work, Identity(), nil, "merge", "-q", "--no-ff", "-m", "newest base", "main"); err != nil {
		t.Fatal(err)
	}
	l.git("push", "-q", "origin", "HEAD:refs/heads/proofmill/T-1")
	l.opened("T-1", "1")
	l.state("1", "closed")
	if got, err := l.list(l.forge); err != nil || len(got) != 1 || got["proofmill/T-1"] != "" {
		t.Error(got, err)
	}
}

func TestCleanupIgnoresABranchOutsideTheAuditLog(t *testing.T) {
	l := newLeft(t)
	for _, id := range []string{"1", "2"} {
		l.push("proofmill/T-" + id)
		l.state(id, "closed")
	}
	l.opened("T-1", "1")
	l.record("T-2", "plan", obj{"plan": obj{"changes": []obj{{"repo": "a/b"}}}}) // a plan is no request
	got, err := l.list(l.forge)
	if _, ok := got["proofmill/T-1"]; err != nil || len(got) != 1 || !ok {
		t.Fatal(got, err)
	}
	l.opened("T-2", "2") // the control: only the log made the difference
	if got, err := l.list(l.forge); err != nil || len(got) != 2 {
		t.Error(got, err)
	}
}

func TestCleanupListsOnlyClosedRequests(t *testing.T) {
	for name, c := range map[string]struct {
		change func(l *left)
		listed bool
	}{
		"closed": {func(*left) {}, true},
		"open":   {func(l *left) { l.state("1", "open") }, false},
		"merged": {func(l *left) { l.state("1", "merged") }, false},
		"gone":   {func(l *left) { l.git("push", "-q", "origin", ":refs/heads/proofmill/T-1") }, false},
		"a person opened another request": {func(l *left) {
			l.forge.found["T-1"] = ports.Request{ID: "7"}
			l.state("7", "open")
		}, false},
		"another open request that the forge does not name": {func(l *left) {
			l.git("push", "-q", "origin", "work:refs/pull/8/head")
			l.state("8", "open")
		}, false},
		"an older request is closed and the new one is open": {func(l *left) {
			l.opened("T-1", "2")
			l.state("2", "open")
		}, false},
		"both are closed": {func(l *left) {
			l.opened("T-1", "2")
			l.state("2", "closed")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLeft(t)
			l.push("proofmill/T-1")
			l.opened("T-1", "1")
			l.state("1", "closed")
			c.change(l)
			if got, err := l.list(l.forge); err != nil || (len(got) == 1) != c.listed {
				t.Error(got, err)
			}
		})
	}
}

func TestCleanupListsTheBranchOfARevert(t *testing.T) {
	l := newLeft(t)
	commit := l.git("rev-parse", "main")
	branch := "proofmill/revert-T-1-" + commit[:12]
	l.push(branch)
	l.opened("T-1", "1")
	l.state("1", "merged")
	l.record("T-1", "revert", obj{"reverts": []Reverted{{Repo: "a/b", URL: cleanupURL + "2", Commits: []string{commit}}}})
	l.state("2", "closed")
	got, err := l.list(l.forge)
	if kept, ok := got[branch]; err != nil || len(got) != 1 || !ok || kept != "" {
		t.Error(got, err)
	}
}

// deaf cannot say one thing: the state of request 1, or the base that git can fetch.
type deaf struct {
	*telling
	base string
}

func (f deaf) Base(context.Context, string) (string, error) { return f.base, nil }

func (f deaf) Landed(ctx context.Context, repo, id string) (ports.Landing, error) {
	if id == "1" && f.base == "main" {
		return ports.Landing{}, errors.New("502 Bad Gateway")
	}
	return f.telling.Landed(ctx, repo, id)
}

func TestCleanupSaysWhatItCannotRead(t *testing.T) {
	l := newLeft(t)
	for _, id := range []string{"1", "2"} {
		l.push("proofmill/T-" + id)
		l.opened("T-"+id, id)
		l.state(id, "closed")
	}
	got, err := l.list(deaf{l.forge, "main"})
	if _, ok := got["proofmill/T-2"]; !ok || len(got) != 1 || err == nil || !strings.Contains(err.Error(), "502") {
		t.Error("an unknown state:", got, err)
	}
	got, err = l.list(deaf{l.forge, "missing"})
	if err != nil || len(got) != 2 || !strings.Contains(got["proofmill/T-1"], "cannot be read") || !strings.Contains(got["proofmill/T-2"], "cannot be read") {
		t.Error("unknown commits:", got, err)
	}
}
