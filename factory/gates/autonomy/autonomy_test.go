package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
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
	conf  *config.Config
	route config.Route
	prot  []string
	test  bool
	n     int
	watch bool
	may   func(job, class string) ports.Decision

	origin *contract.Origin
	now    func(context.Context, *Unit) ([]string, string, error)
	quiet  time.Duration
}

type auditRecord = audit.Record

func newWorld(t *testing.T, level any) *world {
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, log: log, conf: &config.Config{}, forge: &fake{state: map[string]*ports.RequestState{}}, route: config.Route{Autonomy: level}, prot: (&config.Config{}).Protected()}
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
		if _, err := Open(w.record, RouteID(w.conf, w.route), Server(w.conf, w.route), class, w.route.Level(class, w.prot), w.prot, o, []byte(diff), w.origin); err != nil {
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
	s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot, Test: w.test, May: w.may, Watch: w.watch, Now: w.now, Quiet: w.quiet}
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

// A run and after-merge look at the requests too. Who may merge does not change by that.
func TestWatchingNeverMerges(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "auto")
	w.agree(Needed)
	w.practise()
	id := w.open("code", good, safe)
	w.watch = true
	if w.merges(id) {
		t.Fatal("merged while it only watched")
	}
	w.watch = false
	if !w.merges(id) {
		t.Fatal("control: the same request merges")
	}
}

// A company's own policy, such as a freeze, holds a merge back that was decided before.
func TestThePolicyIsAskedBeforeAMerge(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "auto")
	w.agree(Needed)
	w.practise()
	frozen := true
	w.may = func(_, class string) ports.Decision {
		return ports.Decision{Allow: !frozen && class == "code", Reason: "freeze"}
	}
	id := w.open("code", good, safe)
	if w.merges(id) {
		t.Fatal("merged during a freeze")
	}
	if frozen = false; !w.merges(id) {
		t.Error("control: not merged after the freeze")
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
		Open(w.record, RouteID(w.conf, w.route), "", "code", "auto", w.prot, o, []byte(safe), nil)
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
		s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot}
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
		key := Key{RouteID(w.conf, w.route), "code"}
		for i := range c.n {
			job, id := fmt.Sprint("TEST-", i), fmt.Sprint("t", i)
			w.record("autonomy.opened", job, Opened{Key: key, Level: "shadow", Repo: "r", ID: id, Head: "h", Green: true, Test: true})
			w.record("job.opened", job, nil)
			w.record("autonomy.decision", job, event{Route: key.Route, Repo: "r", ID: id, Head: "h", Would: true})
			w.record("autonomy.outcome", job, event{Route: key.Route, Repo: "r", ID: id, Merged: true, Head: "h"})
		}
		w.record("autonomy.revert", "TEST-0", revert{Practised: true, Test: c.test})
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
		{file("db/migrate/1_x.rb", "+    drop_table :users"), "production_database"},
		{file("app/x.rb", "+    remove_column :users, :email"), "data_deletion"},
		{file("app/clean.js", "+await db.users.drop()"), "data_deletion"},
		{file("cmd/clean.go", "+os.Remove(dbPath)"), "data_deletion"},
		{file("docs/clean.md", "+rm --recursive --force /srv"), "data_deletion"},
		{file("infra/stack.py", "+t = 'AWS::IAM::Role'"), "identity_access"},
		{file("infra/stack.py", "+a = 'sts:AssumeRoleWithSAML'"), "identity_access"},
		{file("infra/stack.py", "+sts: x"), "identity_access"},
		{file("docs/run.md", "+  tests: { on: true }"), ""}, // no "sts:"
		{file("main.go", `+const limits = "limits: { open_requests: 3 }"`), ""},
		{file("infra/stack.yaml", "+a: b"), "unclassified"},
		{file("infra/policy.json", "+\"Action\": \"*\""), "unclassified"},
		{file("buildspec.yml", "+- x"), "unclassified"},
		{file("deploy/id_rsa", "+abc"), "unclassified"},
		{file(".npmrc", "+a"), "unclassified"},
		{file("Makefile", "+a"), "unclassified"},
		{file("setup.py", "+a"), "unclassified"},
		{file("web/vite.config.ts", "+a"), "unclassified"},
		{"diff --git a/run.py b/run.py\nold mode 100644\nnew mode 100755\n", "unclassified"},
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
		{"diff --git a/x.bin b/x.bin\nindex 1..2\nGIT binary patch\nliteral 1\n", "unclassified"},
		{"", "unclassified"},

		// A Go function that removes the temporary folder it made itself.
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tif err != nil {\n+\t\treturn err\n+\t}\n+\tdefer os.RemoveAll(tmp)"), ""},
		{file("a_test.go", " \tdir := t.TempDir()\n+\tos.RemoveAll(dir)"), ""},
		{file("a_test.go", "+\tdir := t.TempDir() + \"/../../data\"\n+\tos.RemoveAll(dir)"), "data_deletion"},
		{file("a.go", " func (f *Factory) Reset() {\n+\tdir := f.TempDir()\n+\tos.RemoveAll(dir)"), "data_deletion"},
		{file("a_test.go", "+a") + file("a.go", "+\tdir := f.TempDir()\n+\tos.RemoveAll(dir)"), "data_deletion"},
		{file("a.go", "+\t/*\n+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\t*/\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ts := `\n+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\t`\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tfill(&(tmp))\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\tdefer os.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tdefer os.RemoveAll(data)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tos.RemoveAll(filepath.Dir(tmp))"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tos.RemoveAll(tmp + \"/../data\")"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\ttmp = data\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\ttmp += \"/../data\"\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tx.dir, tmp = a, data\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tall[i], tmp = a, data\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tfor _, tmp = range all {\n+\t\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\teach(func(tmp string) {\n+\t\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tvar tmp string\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tif tmp == \"\" || tmp != old {\n+\t\tos.RemoveAll(tmp)"), ""},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tx := filepath.Join(tmp, \"a\")\n+\tos.RemoveAll(tmp)"), ""},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tclean := func(a, tmp string) {\n+\t\tos.RemoveAll(tmp)\n+\t}"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tclean := func(\n+\t\ttmp string,\n+\t) {\n+\t\tos.RemoveAll(tmp)\n+\t}"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tdefer func() {\n+\t\tos.RemoveAll(tmp)\n+\t}()"), ""},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tif tmp, err = find(); err != nil {\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tfill(&tmp)\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "-\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+}\n+func b(tmp string) {\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n@@ -90,1 +91,2 @@\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tdefer os.RemoveAll(tmp)\n+\tos.Remove(db)"), "data_deletion"},
		{file("a.go", "+\ttmp, err := os.MkdirTemp(\"\", \"x-\")") + file("b.go", "+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp := os.TempDir()\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\ttmp := data\n+\tif x {\n+\t\ttmp, err := os.MkdirTemp(\"\", \"x-\")\n+\t}\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.go", "+\t// tmp, err := os.MkdirTemp(\"\", \"x-\")\n+\tos.RemoveAll(tmp)"), "data_deletion"},
		{file("a.py", "+tmp, err := os.MkdirTemp(\n+os.RemoveAll(tmp)"), "data_deletion"},

		// A schema that only gets new settings, which are off.
		{file("x.schema.json", "+\"keep\": { \"type\": \"array\" },"), ""},
		{file("x.schema.json", " \"a\": {\n+},\n+\"b\": {\n+  \"properties\": { \"on\": { \"default\": false } }\n }"), ""},
		{file("x.schema.json", "-}\n+},\n+\"b\": {\n+  \"type\": \"integer\", \"default\": 0\n+}"), ""},
		{file("x.schema.json", "+\"default\": { \"on\": true },"), "unclassified"},
		{file("x.schema.json", "+\"default\": { \"type\": \"object\" },"), "unclassified"},
		{file("x.schema.json", "+\"b\": { \"on\": true },"), "unclassified"},
		{file("x.schema.json", "+\"b\": { \"default\": true },"), "unclassified"},
		{file("x.schema.json", "+\"b\": { \"properties\": { \"on\": { \"default\": \"yes\" } } },"), "unclassified"},
		{file("x.schema.json", "+\"b\": { \"additionalProperties\": true },"), "unclassified"},
		{file("x.schema.json", "+\"b\": { \"type\": \"object\", \"additionalProperties\": {} },"), "unclassified"},
		{file("x.schema.json", "+\"additionalProperties\": {},"), "unclassified"},
		{file("x.schema.json", "+\"required\": [\"a\"],"), "unclassified"},
		{file("x.schema.json", " \"enum\": [\n+\"auto_now\","), "unclassified"},
		{file("x.schema.json", "-\"default\": 5\n+\"default\": 9"), "unclassified"},
		{file("x.schema.json", "-\"b\": { \"type\": \"string\" },"), "unclassified"},
		{file("x.schema.json", "+\"b\": {},") + file("infra/policy.json", "+\"b\": {},"), "unclassified"},
		{file("x.schema.json", "+\"b\": {},\n@@ -9,1 +10,1 @@\n-\"c\": 1\n+\"c\": 2"), "unclassified"},
		{file("x.schema.json", ""), "unclassified"},
		{"diff --git a/x.schema.json b/x.schema.json\nnew file mode 100644\n--- /dev/null\n+++ b/x.schema.json\n@@ -0,0 +1 @@\n+\"b\": {}\n", "unclassified"},
		{"diff --git a/x.schema.json b/x.schema.json\ndeleted file mode 100644\n", "data_deletion"},

		// Names that only sound like the settings of a build.
		{file("docs/config.md", "+a"), ""},
		{file("factory/config/config.go", "+a"), ""},
		{file(".docs/config.md", "+a"), "unclassified"},
		{file("docs/.config.md", "+a"), "unclassified"},
		{file("config.py", "+a"), "unclassified"},
		{file("web/config.ts", "+a"), "unclassified"},
		{file("build.go", "+a"), "unclassified"},
		{file("config.go", "+a := \"aws_iam\""), "identity_access"},
	} {
		if got := Detect([]byte(c.diff)); got != c.want {
			t.Errorf("want %q, got %q for %s", c.want, got, c.diff)
		}
	}
}

func (w *world) trust() Trust {
	recs, _ := w.log.Records()
	return Replay(recs, false).Trust[Key{RouteID(w.conf, w.route), "code"}]
}

func (w *world) revert(job string, d any) {
	w.t.Helper()
	if err := w.record("autonomy.revert", job, d); err != nil {
		w.t.Fatal(err)
	}
}

// A person merges, takes the change back and reports that before a sweep saw the merge.
func TestRevertBeforeSweep(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "shadow")
	w.agree(2)
	w.practise()
	id := w.open("code", good, safe)
	w.sweep()
	w.forge.state[id].State = "merged"
	recs, _ := w.log.Records()
	if Revert(recs, w.record, "J-"+id, true) == nil {
		t.Error("practised a revert of a request that is not merged")
	}
	if err := Revert(recs, w.record, "J-"+id, false); err != nil {
		t.Fatal(err)
	}
	w.sweep()
	if got := w.trust().Streak; got != 0 {
		t.Error("the reverted change counts as a right decision:", got)
	}
	w.agree(1)
	if got := w.trust().Streak; got != 1 {
		t.Error("control: a later decision counts, got", got)
	}
}

func TestOwnMergesDoNotCount(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "auto")
	w.agree(Needed)
	w.practise()
	if !w.merges(w.open("code", good, safe)) {
		t.Fatal("control: not merged")
	}
	if got := w.trust().Streak; got != Needed {
		t.Error("the factory confirmed itself:", got)
	}
}

// The revert arrives while a sweep is already running.
func TestRevertDuringSweep(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		id := w.open("code", good, safe)
		reads := 0
		s := Sweeper{Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot, Read: func() ([]audit.Record, error) {
			if reads++; reads == 2 && late {
				w.revert("J-2", revert{})
			}
			return w.log.Records()
		}}
		if _, err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if merged := len(w.forge.merged) == 1; merged == late {
			t.Errorf("revert during the sweep %t: request %s merged %t", late, id, merged)
		}
	}
}

func TestTestRevertsDoNotCount(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "shadow")
	w.agree(1)
	w.revert("J-1", revert{Practised: true, Test: true})
	w.revert("J-1", revert{Test: true})
	if got := w.trust(); got.Practised || got.Streak != 1 {
		t.Errorf("test data changed real trust: %+v", got)
	}
	w.revert("J-1", revert{Practised: true})
	if !w.trust().Practised {
		t.Error("control: a real exercise does not count")
	}
}

// A kill after "autonomy.opened" and before "job.opened" makes the next run write the first again.
func TestOpenedTwiceIsOneRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "1", "2"} { // the last one is a second request of the same job
		if _, err := log.Append("x", "autonomy.opened", "T-1", map[string]any{"route": "r", "class": "code", "repo": "a", "id": id}); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := audit.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := Replay(recs, true); len(s.Units) != 2 || s.Units[0].Siblings != 2 {
		t.Errorf("%d requests, %+v", len(s.Units), s.Units[0])
	}
}

// The factory solved a merge conflict in its own request, so there is a new commit. What the forge
// refused before counts for the old one. A commit of somebody else still leaves the merge to a person.
func TestANewCommitOfTheFactoryCounts(t *testing.T) {
	w := newWorld(t, "auto")
	w.agree(Needed)
	w.practise()
	w.forge.refuse = true
	id := w.open("code", good, safe)
	for range tries + 1 {
		s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot}
		s.Sweep(t.Context()) // it tells of the refusal
	}
	w.forge.refuse = false
	w.sweep()
	if len(w.forge.merged) != 0 {
		t.Fatal("control: the forge refused it for good, and it was merged")
	}
	w.forge.state[id].Head = "new"
	w.sweep()
	if len(w.forge.merged) != 0 {
		t.Fatal("nobody judged the new commit, and it was merged")
	}
	o := ports.Opened{Job: "J-" + id, Repo: "team/app", Request: ports.Request{ID: id, Head: "new"}, Evidence: good}
	if _, err := Open(w.record, RouteID(w.conf, w.route), "", "code", "auto", w.prot, o, []byte(safe), nil); err != nil {
		t.Fatal(err)
	}
	w.sweep()
	if !w.merges(id) {
		t.Error("the new commit passed everything, and it is not merged")
	}
}

// late is a forge whose answer about the old commit arrives after the factory opened the request again.
type late struct {
	*fake
	then func()
}

func (l *late) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	st, err := l.fake.State(ctx, repo, id)
	if then := l.then; then != nil {
		l.then = nil
		then()
	}
	return st, err
}

// again is what the router reports after it changed its own request.
func (w *world) again(id, head string, ev []contract.Evidence) {
	w.t.Helper()
	w.forge.state[id].Head = head
	o := ports.Opened{Job: "J-" + id, Repo: "team/app", Request: ports.Request{ID: id, Head: head}, Evidence: ev}
	if _, err := Open(w.record, RouteID(w.conf, w.route), "", "code", "auto", w.prot, o, []byte(safe), nil); err != nil {
		w.t.Fatal(err)
	}
}

// What was decided about the old commit says nothing about the new one, whenever it reaches the log.
func TestAnOldDecisionDoesNotMergeANewCommit(t *testing.T) {
	bad := append(slices.Clone(good), contract.Evidence{Name: "review", Result: "skipped"})
	for name, c := range map[string]struct {
		late   bool
		ev     []contract.Evidence
		merged bool
	}{
		"before the look":              {false, bad, false},
		"during the look":              {true, bad, false},
		"control: before, all is good": {false, good, true},
		"control: during, all is good": {true, good, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "auto")
			w.agree(Needed)
			w.practise()
			id := w.open("code", good, safe)
			f := &late{fake: w.forge, then: func() { w.again(id, "new", c.ev) }}
			if !c.late {
				f.then()
				f.then = nil
			}
			for range 3 {
				s := Sweeper{Read: w.log.Records, Record: w.record, Forge: f, Config: w.conf, Route: w.route, Protected: w.prot}
				if _, err := s.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if merged := len(w.forge.merged) != 0; merged != c.merged {
				t.Errorf("merged: %v", merged)
			}
		})
	}
}

// Records about an old commit, each after the new one was opened.
func TestRecordsOfAnOldCommit(t *testing.T) {
	const route = `["r"]`
	replay := func(recs ...[2]any) *Unit {
		var all []audit.Record
		for i, r := range recs {
			b, _ := json.Marshal(r[1])
			all = append(all, audit.Record{Seq: i + 1, Job: "J", Action: "autonomy." + r[0].(string), Detail: b, At: "2026-01-01T00:00:00Z"})
		}
		u := Replay(all, false).Units
		if len(u) != 1 {
			t.Fatalf("%d requests and not one", len(u))
		}
		return u[0]
	}
	open := func(head string) [2]any {
		return [2]any{"opened", Opened{Key: Key{route, "code"}, Level: "auto_now", Repo: "a/b", ID: "1", Head: head, Green: true, Review: "of " + head, Origin: &contract.Origin{Text: head}}}
	}
	about := func(kind, head string) [2]any {
		return [2]any{kind, event{Route: route, Repo: "a/b", ID: "1", Head: head, Would: true, Merged: true, Checks: []string{"ci"}, Why: "w"}}
	}
	for _, head := range []string{"old", "new"} {
		counts := head == "new" // the control
		u := replay(open("old"), open("new"), about("decision", head), about("checks", head), about("merging", head), about("merge_failed", head), about("merge_failed", head), about("merge_failed", head))
		if (u.Would != nil) != counts || (len(u.Checks) == 1) != counts || u.Since.IsZero() == counts || u.Ours != counts || u.Failed() != counts {
			t.Errorf("records about %s: %+v", head, u)
		}
	}
	u := replay(open("old"), about("decision", "old"), about("checks", "old"), about("held", "old"), about("merging", "old"), about("merge_failed", "old"), open("new"))
	if u.Head != "new" || u.Review != "of new" || u.Origin.Text != "new" || u.Would != nil || u.Checks != nil || !u.Since.IsZero() || u.Held != "" || u.Ours || u.refusals != 0 {
		t.Errorf("the new commit does not start anew: %+v", u)
	}
	// The same commit was judged again after a restart, and this time a check failed.
	worse := open("old")
	bad := worse[1].(Opened)
	bad.Green, bad.Why = false, "unit test: failed"
	if u := replay(open("old"), about("decision", "old"), [2]any{"opened", bad}); u.Green || u.Would != nil {
		t.Errorf("the first judgement counts, and not the last one: %+v", u)
	}
	if u := replay(open("old"), about("decision", "old"), worse); u.Would == nil {
		t.Error("control: the same record twice changes nothing")
	}
	// The forge merged the old commit, and its answer came late. The main branch still has to be watched.
	if u := replay(open("old"), about("merging", "old"), open("new"), about("outcome", "old")); !u.Ours || !u.Merged {
		t.Errorf("a merge of the factory is taken for one of a person: %+v", u)
	}
	if u := replay(open("old"), open("new"), about("outcome", "new")); u.Ours || !u.Merged {
		t.Errorf("control: a merge of a person is taken for one of the factory: %+v", u)
	}
}

// The project gets another writer while a request is open. The request stays one.
func TestAnotherModelDuringARequest(t *testing.T) {
	for _, change := range []bool{false, true} {
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		id := w.open("code", good, safe)
		if change {
			w.conf.Models = map[string]config.Model{"writer": {Model: "newer"}}
			w.agree(Needed) // it has to earn its own trust
			recs, _ := w.log.Records()
			if err := Revert(recs, w.record, "J-"+fmt.Sprint(w.n), true); err != nil {
				t.Fatal(err)
			}
		}
		w.again(id, "new", good)
		recs, _ := w.log.Records()
		for _, u := range Replay(recs, false).Units {
			if u.Job == "J-"+id && (u.Siblings != 1 || u.Head != "new" || u.Route != RouteID(w.conf, w.route)) {
				t.Errorf("another model %v: %+v", change, u)
			}
		}
		if w.sweep(); !w.merges(id) {
			t.Errorf("another model %v: it does not merge alone", change)
		}
	}
}

func TestPractisedRevertNamesWhatIsMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "auto")
	w.open("code", good, safe)
	recs, _ := w.log.Records()
	err := Revert(recs, w.record, "J-1", true)
	if err == nil || errors.Is(err, ErrNoUnit) || !strings.Contains(err.Error(), "not merged") {
		t.Fatalf("a revert practised on an open request: %v", err)
	}
	if err := Revert(recs, w.record, "J-9", true); !errors.Is(err, ErrNoUnit) {
		t.Fatalf("a revert practised on an unknown job: %v", err)
	}
}

// A person merged, but no sweep has seen it yet. The exercise must say what is missing.
func TestAnExerciseBeforeTheSweepSaysSo(t *testing.T) {
	recs := []audit.Record{{Seq: 1, Job: "shop-1", Action: "autonomy.opened", Detail: []byte(`{"repo":"a/b","id":"1"}`)}}
	none := func(string, string, any) error { t.Error("it was recorded"); return nil }
	if err := Revert(recs, none, "shop-1", true); err == nil || !strings.Contains(err.Error(), "run `proofmill autonomy`") {
		t.Error(err)
	}
	if err := Revert(recs, none, "shop-2", true); !errors.Is(err, ErrNoUnit) {
		t.Error("control:", err)
	}
}

// Trust says how good the changes of a class were. A person who asked for changes speaks about this one.
func TestAutoWaitsWhenSomebodyObjects(t *testing.T) {
	for name, change := range map[string]func(*ports.RequestState){
		"changes asked for": func(s *ports.RequestState) { s.Against = []string{"carl"} },
		"a conflict":        func(s *ports.RequestState) { s.Conflict = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "auto")
			w.agree(Needed)
			w.practise()
			id := w.open("code", good, safe)
			before := *w.forge.state[id]
			change(w.forge.state[id])
			if w.merges(id) {
				t.Error("merged against it")
			}
			*w.forge.state[id] = before
			if !w.merges(id) {
				t.Error("control: it does not merge after that is settled")
			}
		})
	}
}
