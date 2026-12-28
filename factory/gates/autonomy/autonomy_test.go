package autonomy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

const safe = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n"

// fake is a forge in memory. merged counts merges by the factory.
type fake struct {
	ports.Forge
	state  map[string]*ports.RequestState
	merged []string
	refuse bool
}

func (f *fake) State(_ context.Context, _, id string) (ports.RequestState, error) {
	return *f.state[id], nil
}

func (f *fake) Merge(_ context.Context, _, id, head string) error {
	if f.refuse || f.state[id].Head != head {
		return errors.New("refused")
	}
	f.merged = append(f.merged, id)
	f.state[id].State = "merged"
	return nil
}

type world struct {
	t     *testing.T
	log   *audit.Log
	forge *fake
	route config.Route
	prot  []string
	test  bool
	n     int
}

func newWorld(t *testing.T, level any) *world {
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, log: log, forge: &fake{state: map[string]*ports.RequestState{}}, route: config.Route{Autonomy: level}, prot: (&config.Config{}).Protected()}
}

func (w *world) record(action, job string, d any) error {
	_, err := w.log.Append("test", action, job, d)
	return err
}

var good = []contract.Evidence{{Name: "patch", Result: "passed"}, {Name: "unit test", Result: "passed"}}

// open opens one request for each diff in one job.
func (w *world) open(class string, ev []contract.Evidence, diffs ...string) string {
	w.t.Helper()
	w.n++
	id := fmt.Sprint(w.n)
	for i, diff := range diffs {
		id := id
		if i > 0 {
			id += "b"
		}
		w.forge.state[id] = &ports.RequestState{State: "open", Head: "h" + id, CI: "passed"}
		o := ports.Opened{Job: "J-" + fmt.Sprint(w.n), Repo: "team/app", Request: ports.Request{ID: id, Head: "h" + id}, Evidence: ev}
		if _, err := Open(w.record, RouteID(w.route), class, w.route.Level(class, w.prot), w.prot, o, []byte(diff)); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := w.record("job.opened", "J-"+fmt.Sprint(w.n), nil); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *world) sweep() {
	w.t.Helper()
	s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Route: w.route, Protected: w.prot, Test: w.test}
	if _, err := s.Sweep(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// agree runs n shadow decisions that a person confirms.
func (w *world) agree(n int) {
	w.t.Helper()
	for range n {
		id := w.open("code", good, safe)
		w.sweep()
		w.forge.state[id].State = "merged"
		w.sweep()
	}
}

func (w *world) practise() {
	w.t.Helper()
	recs, _ := w.log.Records()
	if err := Revert(recs, w.record, "J-1", true); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) merges(id string) bool {
	w.t.Helper()
	w.sweep()
	w.sweep()
	return strings.Contains(" "+strings.Join(w.forge.merged, " ")+" ", " "+id+" ")
}

func TestUnlock(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "auto")
	w.agree(Needed - 1)
	w.practise()
	id := w.open("code", good, safe)
	if w.merges(id) {
		t.Fatal("merged after 19 right decisions")
	}
	w.forge.state[id].State = "merged" // the person makes it 20
	w.sweep()
	id = w.open("code", good, safe)
	if !w.merges(id) {
		t.Fatal("not merged after 20 right decisions and a practised revert")
	}

	// One real revert, and the class is back at shadow.
	recs, _ := w.log.Records()
	if err := Revert(recs, w.record, "J-"+id, false); err != nil {
		t.Fatal(err)
	}
	id = w.open("code", good, safe)
	if w.merges(id) {
		t.Fatal("merged after a real revert")
	}
	w.forge.state[id].State = "merged"
	w.agree(Needed - 2)
	if w.merges(w.open("code", good, safe)) {
		t.Fatal("merged with 19 since the revert")
	}
	w.forge.state[fmt.Sprint(w.n)].State = "merged"
	w.sweep()
	if !w.merges(w.open("code", good, safe)) {
		t.Fatal("control: 20 since the revert unlock again")
	}
}

func TestWhatNeverMerges(t *testing.T) {
	t.Parallel()
	type c struct {
		name    string
		level   any
		prepare func(w *world)
		open    func(w *world) string
	}
	one := func(class string, ev []contract.Evidence, diffs ...string) func(*world) string {
		return func(w *world) string { return w.open(class, ev, diffs...) }
	}
	skipped := append([]contract.Evidence{{Name: "review", Result: "skipped"}}, good...)
	change := func(f func(*ports.RequestState)) func(*world) string {
		return func(w *world) string { id := w.open("code", good, safe); f(w.forge.state[id]); return id }
	}
	iam := "diff --git a/main.tf b/main.tf\n--- a/main.tf\n+++ b/main.tf\n@@ -1 +1 @@\n+resource \"aws_iam_role\" \"x\" {}\n"
	cases := []c{
		{"level shadow", "shadow", nil, one("code", good, safe)},
		{"level propose", "propose", nil, one("code", good, safe)},
		{"another class", "auto", nil, one("docs", good, safe)},
		{"a skipped check", "auto", nil, one("code", skipped, safe)},
		{"no check at all", "auto", nil, one("code", good[:1], safe)},
		{"no patch to look at", "auto", nil, one("code", good, "")},
		{"no class", "auto", nil, one("", good, safe)},
		{"class code, content identity", "auto", nil, one("code", good, iam)},
		{"another repo of the job is protected", "auto", nil, one("code", good, safe, iam)},
		{"two repos", "auto", nil, one("code", good, safe, safe)},
		{"CI still runs", "auto", nil, change(func(s *ports.RequestState) { s.CI = "pending" })},
		{"no CI", "auto", nil, change(func(s *ports.RequestState) { s.CI = "none" })},
		{"CI failed", "auto", nil, change(func(s *ports.RequestState) { s.CI = "failed" })},
		{"a person pushed", "auto", nil, change(func(s *ports.RequestState) { s.Head = "other" })},
		{"level lowered later", "auto", nil, func(w *world) string { id := w.open("code", good, safe); w.route.Autonomy = "shadow"; return id }},
		{"class protected by the overlay", "auto", func(w *world) { w.prot = append(w.prot, "code") }, one("code", good, safe)},
		{"a person merged after a push", "auto", func(w *world) {
			defer func(l any) { w.route.Autonomy = l }(w.route.Autonomy)
			w.route.Autonomy = "shadow" // else the factory is faster than the person
			id := w.open("code", good, safe)
			w.sweep()
			w.forge.state[id].Head, w.forge.state[id].State = "other", "merged"
			w.sweep()
		}, one("code", good, safe)},
		{"a person closed one", "auto", func(w *world) {
			defer func(l any) { w.route.Autonomy = l }(w.route.Autonomy)
			w.route.Autonomy = "shadow" // else the factory is faster than the person
			id := w.open("code", good, safe)
			w.sweep()
			w.forge.state[id].State = "closed"
			w.sweep()
		}, one("code", good, safe)},
		{"a person merged what the factory would not", "auto", func(w *world) {
			id := w.open("code", skipped, safe)
			w.sweep()
			w.forge.state[id].State = "merged"
			w.sweep()
		}, one("code", good, safe)},
	}
	for _, p := range (&config.Config{}).Protected() {
		cases = append(cases, c{"class " + p, map[string]any{"default": "auto", p: "auto"}, nil, one(p, good, safe)})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "auto")
			w.agree(Needed)
			w.practise()
			control := w.open("code", good, safe)
			if !w.merges(control) {
				t.Fatal("control: a good change does not merge")
			}
			w.forge.merged = nil
			w.route.Autonomy = c.level
			if c.prepare != nil {
				c.prepare(w)
			}
			if w.merges(c.open(w)) {
				t.Error("merged")
			}
		})
	}
	t.Run("no practised revert", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "auto")
		w.agree(Needed)
		if w.merges(w.open("code", good, safe)) {
			t.Error("merged")
		}
	})
	t.Run("the job did not end", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		w.forge.state["x"] = &ports.RequestState{State: "open", Head: "hx", CI: "passed"}
		o := ports.Opened{Job: "J-x", Repo: "team/app", Request: ports.Request{ID: "x", Head: "hx"}, Evidence: good}
		Open(w.record, RouteID(w.route), "code", "auto", w.prot, o, []byte(safe))
		if w.merges("x") {
			t.Error("merged")
		}
	})
	t.Run("the forge refuses", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		w.forge.refuse = true
		w.open("code", good, safe)
		s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Route: w.route, Protected: w.prot}
		for range tries {
			if _, err := s.Sweep(t.Context()); err == nil {
				t.Error("the refusal is silent")
			}
		}
		if _, err := s.Sweep(t.Context()); err != nil {
			t.Error("tried again:", err)
		}
	})
}

// History that is marked as test data unlocks auto in a test and nowhere else.
func TestReplayedTestData(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n    int
		test bool
		want bool
	}{{Needed - 1, true, false}, {Needed, true, true}, {Needed, false, false}} {
		w := newWorld(t, "auto")
		w.test = c.test
		key := Key{RouteID(w.route), "code"}
		for i := range c.n {
			job, id := fmt.Sprint("TEST-", i), fmt.Sprint("t", i)
			w.record("autonomy.opened", job, Opened{Key: key, Level: "shadow", Repo: "r", ID: id, Head: "h", Green: true, Test: true})
			w.record("job.opened", job, nil)
			w.record("autonomy.decision", job, event{Repo: "r", ID: id, Would: true})
			w.record("autonomy.outcome", job, event{Repo: "r", ID: id, Merged: true, Head: "h"})
		}
		w.record("autonomy.revert", "TEST-0", revert{true})
		if got := w.merges(w.open("code", good, safe)); got != c.want {
			t.Errorf("%+v: merged %t", c, got)
		}
	}
}

func TestDetect(t *testing.T) {
	t.Parallel()
	file := func(name, lines string) string {
		return "diff --git a/" + name + " b/" + name + "\n--- a/" + name + "\n+++ b/" + name + "\n@@ -1,3 +1,3 @@\n" + lines + "\n"
	}
	for _, c := range []struct{ diff, want string }{
		{safe, ""},
		{file("web/app.js", "+const total = price * count"), ""},
		{file("db.sql", "+DROP TABLE users;"), "production_database"},
		{file("clean.sh", "+rm -rf /srv/data"), "data_deletion"},
		{file("main.tf", "-resource \"aws_s3_bucket\" \"logs\" {"), "data_deletion"},
		{file("main.tf", " resource \"aws_db_instance\" \"main\" {\n-  instance_class = \"a\"\n+  instance_class = \"b\""), "production_database"},
		{file("k8s/x.yaml", "+kind: ClusterRoleBinding"), "identity_access"},
		{file("main.tf", "+  cidr_blocks = [\"0.0.0.0/0\"]"), "network_exposure"},
		{file("app/.env.production", "+A=b"), "secrets"},
		{file("sub/.github/workflows/x.yml", "+on: push"), "ci_config"},
		{file("Jenkinsfile", "+x"), "ci_config"},
		{file("factory.yaml", "+x"), "factory_policy"},
		{"diff --git \"a/.github/\\303\\244.yml\" \"b/.github/\\303\\244.yml\"\nnew file mode 100644\n", "ci_config"},
		{"diff --git a/x.bin b/x.bin\nindex 1..2\nGIT binary patch\nliteral 1\n", "unreadable"},
		{"", "unreadable"},
	} {
		if got := Detect([]byte(c.diff)); got != c.want {
			t.Errorf("want %q, got %q for %s", c.want, got, c.diff)
		}
	}
}
