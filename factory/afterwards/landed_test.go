package afterwards

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	_ "github.com/itumor/proofmill/factory/gates"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
	_ "github.com/itumor/proofmill/factory/provider"
)

// telling is a forge that says how its requests landed, as GitHub, GitLab and Gitea do.
type telling struct {
	*fakeForge
	landings map[string]ports.Landing // by repo and number
	found    map[string]ports.Request // by branch
}

func (f *telling) Landed(_ context.Context, repo, id string) (ports.Landing, error) {
	return f.landings[repo+" "+id], nil
}

func (f *telling) Find(_ context.Context, _, _, branch string) (ports.Request, error) {
	for part, r := range f.found {
		if strings.Contains(branch, part) {
			return r, nil
		}
	}
	return ports.Request{}, ports.ErrNotFound
}

// tree is a repo on a forge with a working copy, which plays all the people.
type tree struct {
	t          *testing.T
	bare, work string
	day        int // every commit is one day younger than the one before
}

func newTree(t *testing.T, files map[string]string) *tree {
	dir := t.TempDir()
	x := &tree{t: t, bare: filepath.Join(dir, "remote.git"), work: filepath.Join(dir, "work")}
	if _, err := git(t.Context(), dir, nil, nil, "init", "-q", "--bare", "-b", "main", x.bare); err != nil {
		t.Fatal(err)
	}
	if _, err := git(t.Context(), dir, nil, nil, "clone", "-q", x.bare, x.work); err != nil {
		t.Fatal(err)
	}
	x.git("checkout", "-qB", "main")
	x.commit("first", files)
	return x
}

func (x *tree) git(args ...string) string {
	x.t.Helper()
	at := time.Date(2026, 1, 1+x.day, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	out, err := git(x.t.Context(), x.work, []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost",
		"GIT_AUTHOR_DATE=" + at, "GIT_COMMITTER_DATE=" + at}, nil, args...)
	if err != nil {
		x.t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func (x *tree) commit(message string, files map[string]string) string {
	x.t.Helper()
	x.day++
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(x.work, name), []byte(text), 0o600); err != nil {
			x.t.Fatal(err)
		}
	}
	x.git("add", "-A")
	x.git("commit", "-qm", message)
	return x.git("rev-parse", "HEAD")
}

func lines(change map[int]string) map[string]string {
	var b strings.Builder
	for i := 1; i <= 12; i++ {
		text, ok := change[i]
		if !ok {
			text = "line"
		}
		b.WriteString(text + "\n")
	}
	return map[string]string{"x": b.String()}
}

// Every way in which a forge merges, each with a repair commit in the request and with somebody
// else's change on the line next to it. The revert takes back the whole request and nothing else.
func TestTheWholeRequestIsReverted(t *testing.T) {
	for way, land := range map[string]func(x *tree) string{
		"merge commit": func(x *tree) string {
			x.git("merge", "-q", "--no-ff", "-m", "merge", "change")
			return x.git("rev-parse", "HEAD")
		},
		"squash": func(x *tree) string {
			x.git("merge", "-q", "--squash", "change")
			return x.commit("Repair the lines (#1)", nil)
		},
		"squash and merge commit": func(x *tree) string {
			x.git("checkout", "-qb", "squashed")
			x.git("merge", "-q", "--squash", "change")
			x.commit("Repair the lines", nil)
			x.git("checkout", "-q", "main")
			x.git("merge", "-q", "--no-ff", "-m", "merge", "squashed")
			return x.git("rev-parse", "HEAD")
		},
		"rebase": func(x *tree) string {
			x.git("checkout", "-qb", "rebased", "change")
			x.git("rebase", "-q", "main")
			x.git("checkout", "-q", "main")
			x.git("merge", "-q", "--ff-only", "rebased")
			return x.git("rev-parse", "HEAD")
		},
		"rebase and merge commit": func(x *tree) string {
			x.git("checkout", "-qb", "rebased", "change")
			x.git("rebase", "-q", "main")
			x.git("checkout", "-q", "main")
			x.git("merge", "-q", "--no-ff", "-m", "merge", "rebased")
			return x.git("rev-parse", "HEAD")
		},
		"fast-forward": nil,
	} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			x := newTree(t, lines(nil))
			base := x.git("rev-parse", "HEAD")
			x.git("checkout", "-qb", "change")
			x.commit("a-b-1: repair the lines", lines(map[int]string{6: "wrong"}))
			head := x.commit("a-b-1: repair the lines", lines(map[int]string{6: "changed"}))
			x.git("push", "-q", "origin", "HEAD:refs/pull/1/head")
			x.git("checkout", "-q", "main")
			want := lines(nil)["x"]
			if land == nil {
				x.git("merge", "-q", "--ff-only", "change")
				land = func(*tree) string { return head }
			} else {
				x.commit("somebody else", lines(map[int]string{4: "other"}))
				want = lines(map[int]string{4: "other"})["x"]
			}
			commit := land(x)
			x.git("push", "-q", "origin", "main")

			at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
			f := &telling{fakeForge: &fakeForge{remotes: map[string]string{"a/b": x.bare}},
				landings: map[string]ports.Landing{"a/b 1": {State: "merged", Commit: commit, Base: base, Head: head, At: at}}}
			q := request{repo: "a/b", id: "1", url: "u1"}
			m, err := locate(t.Context(), f, "a-b-1", q, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if !m.at.Equal(at) {
				t.Errorf("merged at %v, the forge says %v", m.at, at)
			}
			if _, err := revert(t.Context(), f, job{key: "a-b-1", requests: []request{q}}, "it broke"); err != nil || len(f.opened) != 1 {
				t.Fatalf("%d requests: %v", len(f.opened), err)
			}
			got, err := patchShow(t, x.bare, f.opened[0].Branch)
			if err != nil || got != want {
				t.Errorf("%v: after the revert the file is\n%swant\n%s", err, got, want)
			}
		})
	}
}

func patchShow(t *testing.T, bare, branch string) (string, error) {
	t.Helper()
	out, err := git(t.Context(), bare, nil, nil, "show", "refs/heads/"+branch+":x")
	return out + "\n", err
}

func TestARevertThatAPersonClosedStaysClosed(t *testing.T) {
	x := newTree(t, lines(nil))
	x.git("checkout", "-qb", "change")
	head := x.commit("a-b-1: repair", lines(map[int]string{6: "changed"}))
	x.git("push", "-q", "origin", "HEAD:refs/pull/1/head")
	x.git("checkout", "-q", "main")
	x.git("merge", "-q", "--no-ff", "-m", "merge", "change")
	x.git("push", "-q", "origin", "main")
	for state, want := range map[string]string{"open": "", "closed": "closed", "merged": "already"} {
		f := &telling{fakeForge: &fakeForge{remotes: map[string]string{"a/b": x.bare}},
			landings: map[string]ports.Landing{"a/b 1": {State: "merged", Commit: x.git("rev-parse", "main"), Head: head}, "a/b 2": {State: state}},
			found:    map[string]ports.Request{"revert-": {ID: "2", URL: "https://forge.example/a/b/pulls/2"}}}
		done, err := revert(t.Context(), f, job{key: "a-b-1", requests: []request{{repo: "a/b", id: "1", url: "u1"}}}, "it broke")
		if err != nil || len(done) != 1 {
			t.Fatal(state, done, err)
		}
		if (done[0].URL != "") != (want == "") || !strings.Contains(done[0].Skipped, want) {
			t.Errorf("%s: %+v", state, done[0])
		}
	}
}

func logOf(t *testing.T, key string, records ...any) []audit.Record {
	t.Helper()
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(records); i += 2 {
		if _, err := log.Append("test", records[i].(string), key, records[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

type obj = map[string]any

func TestFindJob(t *testing.T) {
	plan := func(repos ...string) obj {
		var changes []obj
		for _, r := range repos {
			changes = append(changes, obj{"repo": r, "files": []string{"x"}})
		}
		return obj{"plan": obj{"changes": changes, "risk_class": "code"}}
	}
	opened := func(urls ...string) obj { return obj{"result": obj{"requests": urls}} }
	cases := map[string]struct {
		conn   config.Connection
		repos  []string
		url    string
		state  string
		repo   string
		number string
	}{
		"github.com without a url":           {config.Connection{Type: "github"}, []string{"acme/app"}, "https://github.com/acme/app/pull/7", "job.opened", "acme/app", "7"},
		"gitlab.com without a url":           {config.Connection{Type: "gitlab"}, []string{"acme/app"}, "https://gitlab.com/acme/app/-/merge_requests/7", "job.opened", "acme/app", "7"},
		"a port that is the default one":     {config.Connection{Type: "gitlab", URL: "https://Git.example.com:443/"}, []string{"acme/app"}, "https://git.example.com/acme/app/-/merge_requests/7", "job.opened", "acme/app", "7"},
		"a forge with another address":       {config.Connection{Type: "gitea", URL: "http://gitea:3000"}, []string{"acme/app"}, "https://git.example.com/acme/app/pulls/7", "job.opened", "acme/app", "7"},
		"capital letters in the config":      {config.Connection{Type: "github"}, []string{"Acme/App"}, "https://github.com/acme/app/pull/7", "job.opened", "Acme/App", "7"},
		"a group with the name of an owner":  {config.Connection{Type: "gitlab"}, []string{"x/acme/app", "acme/app"}, "https://gitlab.com/x/acme/app/-/merge_requests/7", "job.opened", "x/acme/app", "7"},
		"the same, listed the other way":     {config.Connection{Type: "gitlab"}, []string{"acme/app", "x/acme/app"}, "https://gitlab.com/x/acme/app/-/merge_requests/7", "job.opened", "x/acme/app", "7"},
		"a request whose CI failed at first": {config.Connection{Type: "github"}, []string{"acme/app"}, "https://github.com/acme/app/pull/7", "job.refused", "acme/app", "7"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			conf := &config.Config{Connections: map[string]config.Connection{"f": c.conn}, Routes: []config.Route{{}}}
			conf.Routes[0].To.Connection, conf.Routes[0].To.Repos = "f", c.repos
			j, err := findJob(conf, logOf(t, "acme-app-1", "plan", plan(c.repos...), c.state, opened(c.url)), "acme-app-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(j.requests) != 1 || j.requests[0].repo != c.repo || j.requests[0].id != c.number {
				t.Errorf("%+v", j.requests)
			}
		})
	}
	// Two forges with the same repo: the address decides.
	conf := &config.Config{Connections: map[string]config.Connection{"a": {Type: "gitea", URL: "https://a.example"}, "b": {Type: "gitea", URL: "https://b.example"}}, Routes: make([]config.Route, 2)}
	for i, name := range []string{"a", "b"} {
		conf.Routes[i].To.Connection, conf.Routes[i].To.Repos = name, []string{"acme/app"}
	}
	recs := logOf(t, "acme-app-1", "plan", plan("acme/app"), "job.opened", opened("https://b.example/acme/app/pulls/7"))
	if j, err := findJob(conf, recs, "acme-app-1"); err != nil || j.route != 1 {
		t.Errorf("route %d: %v", j.route, err)
	}
	recs = logOf(t, "acme-app-1", "plan", plan("acme/app"), "job.opened", opened("https://c.example/acme/app/pulls/7"))
	if j, err := findJob(conf, recs, "acme-app-1"); err == nil {
		t.Errorf("an address of neither forge leads to route %d", j.route)
	}
	// A person knows the number of the ticket, the log knows the name of the job.
	for _, known := range []string{"1", "ACME-APP-1"} {
		if _, err := findJob(conf, recs, known); err == nil || !strings.Contains(err.Error(), "did you mean acme-app-1") {
			t.Errorf("%s: %v", known, err)
		}
	}
	if _, err := findJob(conf, recs, "11"); err == nil || strings.Contains(err.Error(), "did you mean") {
		t.Errorf("11: %v", err)
	}
}

// Only a revert that took something back ends the watch, and an exercise never does.
func TestWhatEndsTheWatch(t *testing.T) {
	entry := func(url string) []Reverted {
		return []Reverted{{Repo: "a/one", URL: url}, {Repo: "b/two", Skipped: "not merged"}}
	}
	for name, c := range map[string]struct {
		action string
		detail any
		one    bool
	}{
		"healthy":                       {"after.healthy", Seen{Job: "T-1", Repo: "a/one"}, true},
		"a revert that a person wanted": {"revert", obj{"reverts": entry("u")}, true},
		"undo before the merge":         {"revert", obj{"reverts": entry("")}, false},
		"an exercise":                   {"revert", obj{"reverts": entry("u"), "practised": true}, false},
		"a revert that stopped":         {"revert", obj{"reverts": entry("u"), "error": "x"}, false},
	} {
		got := finished(logOf(t, "T-1", c.action, c.detail))
		if got["T-1 a/one"] != c.one || got["T-1 b/two"] {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A policy that stops new work must not keep the trust of a class whose merge was wrong.
func TestAFreezeDoesNotHideAWrongMerge(t *testing.T) {
	for name, c := range map[string]struct {
		refuse, role string
		lost         bool
	}{"new work is frozen": {"start", "operator", true}, "everything is frozen": {".", "operator", false}, "a viewer": {"nothing", "viewer", false}} {
		for _, way := range []string{"undo", "broken"} {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "gate.sh"), []byte("grep -q '\"action\":\"[a-z]*"+c.refuse+"' && a=false || a=true; echo '{\"output\":{\"allow\":'$a',\"policy_version\":\"1\",\"reason\":\"freeze\"}}'\n"), 0o600)
			conf := &config.Config{Dir: dir, Connections: map[string]config.Connection{"forge": {Type: "gitea", URL: "http://127.0.0.1:1"}},
				Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"on": true, "provider": "exec:sh ./gate.sh"}}}}
			r := config.Route{Autonomy: "auto_now"}
			r.To.Connection, r.To.Repos = "forge", []string{"a/one"}
			conf.Routes = []config.Route{r}
			s, err := Open(command.Env{Config: conf, Data: dir, Actor: "ann", Role: c.role})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range []struct {
				action string
				detail any
			}{{"plan", obj{"plan": obj{"changes": []obj{{"repo": "a/one", "files": []string{"x"}}}, "risk_class": "code"}}},
				{"autonomy.opened", obj{"repo": "a/one", "id": "1"}}, {"job.opened", obj{"result": obj{"requests": []string{"http://127.0.0.1:1/a/one/pulls/1"}}}}} {
				if err := s.Record(x.action, "T-1", x.detail); err != nil {
					t.Fatal(err)
				}
			}
			if way == "undo" {
				_, err = Undo(t.Context(), s.Env, "T-1", false)
			} else {
				_, err = s.broken(t.Context(), s.RouteEnv(0), nil, job{key: "T-1"}, "a/one", "broken")
			}
			if err == nil || !strings.Contains(err.Error(), "refused: ") {
				t.Errorf("%s, %s: a draft was not refused: %v", name, way, err)
			}
			b, _ := os.ReadFile(audit.File(dir))
			if got := strings.Contains(string(b), `"action":"autonomy.revert"`); got != c.lost {
				t.Errorf("%s, %s: the class lost its trust: %v", name, way, got)
			}
			// A merge that went wrong ends the merges at once, and no policy can hinder that.
			if got := strings.Contains(string(b), `"action":"autonomy.off"`); got != (c.lost || way == "broken") {
				t.Errorf("%s, %s: merging at once is off: %v", name, way, got)
			}
		}
	}
}

// A project that merges at once shares its repo with one that does not. A failure there counts for both, the
// same failure counts once, and an undo later is another one.
func TestAFailureInASharedRepo(t *testing.T) {
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	conf := &config.Config{Routes: []config.Route{{Autonomy: "auto_now"}, {Autonomy: "auto"}, {Autonomy: "auto"}}}
	for i, repo := range []string{"a/one", "a/one", "a/two"} {
		conf.Routes[i].To.Repos = []string{repo}
	}
	s := Session{Env: command.Env{Actor: "test", Config: conf}, log: log}
	off := func(route int, cause string) bool {
		t.Helper()
		if err := s.off(job{key: "T-1", route: route, requests: []request{{repo: "a/one", id: "1"}}}, cause, "it broke"); err != nil {
			t.Fatal(err)
		}
		recs, err := log.Records()
		if err != nil {
			t.Fatal(err)
		}
		return autonomy.Replay(recs, false).Locked(conf, conf.Routes[0]) != nil
	}
	if off(2, "broken a/two") {
		t.Error("control: a failure in another repo turned it off")
	}
	if !off(1, "broken a/one") {
		t.Error("a failure in the same repo turned nothing off")
	}
	if err := autonomy.TurnOn(s.Record, conf, conf.Routes[0], autonomy.ByAdmin); err != nil {
		t.Fatal(err)
	}
	if off(1, "broken a/one") {
		t.Error("the same failure undid what the admin decided")
	}
	if !off(1, "undo") {
		t.Error("an undo after that turned nothing off")
	}
}
