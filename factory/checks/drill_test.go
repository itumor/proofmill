package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// yard is a forge on the disk with a sandbox that runs checks here and lets answer play the reviewer.
type yard struct {
	remote string // a bare repo
	data   string
	cfg    *config.Config
	answer func(diff string) string

	mu     sync.Mutex
	writes []string // calls of the forge that change something
	asked  int      // how often the reviewer was asked
	landed map[string]ports.Landing

	survivors string // what the reviewer was last told about mistakes that no check noticed
}

// ground is the yard of the test that runs. Providers are registered once for the whole program.
var ground *yard

func init() {
	ports.Register("request", "yard", func(ports.Env) (ports.Forge, error) { return ground, nil })
	ports.Register("sandbox", "yard", func(ports.Env) (ports.Sandbox, error) { return ground, nil })
	ports.Register("model_choice", "yard", func(ports.Env) (ports.Models, error) { return ground, nil })
}

func (y *yard) wrote(call string) error {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.writes = append(y.writes, call)
	return errors.New("the forge got a call that writes: " + call)
}

func (y *yard) Base(context.Context, string) (string, error) { return "main", nil }
func (y *yard) Remote(string) (string, []string, []string)   { return y.remote, nil, nil }
func (y *yard) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}
func (y *yard) State(context.Context, string, string) (ports.RequestState, error) {
	return ports.RequestState{State: "merged"}, nil
}
func (y *yard) Landed(_ context.Context, _, id string) (ports.Landing, error) {
	return y.landed[id], nil
}
func (y *yard) Open(context.Context, ports.OpenIn) (ports.Request, error) {
	return ports.Request{}, y.wrote("open")
}
func (y *yard) Merge(context.Context, string, string, string) error { return y.wrote("merge") }

// The optional part of a forge, which can write too.
func (y *yard) Server() string                                         { return "" }
func (y *yard) MayWrite(context.Context, string, string) (bool, error) { return true, nil }
func (y *yard) Approve(context.Context, string, string, string) (string, error) {
	return "", y.wrote("approve")
}
func (y *yard) MainCI(context.Context, string, string) (string, string, error) {
	return "none", "", nil
}

func (y *yard) Worker(role string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Command: []string{"c"}, Model: "m/" + role}, nil
}
func (y *yard) Ready(context.Context, string) error { return nil }
func (y *yard) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Role == "" {
		return (&here{}).Run(ctx, r)
	}
	y.mu.Lock()
	y.asked++
	y.mu.Unlock()
	left, _ := os.ReadFile(filepath.Join(r.Source, "survivors.txt")) // it is there only when some survived
	y.survivors = string(left)
	diff, err := os.ReadFile(filepath.Join(r.Source, "change.diff"))
	if err != nil {
		return ports.Outcome{}, err
	}
	return ports.Outcome{Usage: contract.Usage{InputTokens: 7, USD: 0.25, Measured: true}},
		os.WriteFile(filepath.Join(r.Result, "review.json"), []byte(y.answer(string(diff))), 0o600)
}

func (y *yard) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// refs is everything that a push could change.
func (y *yard) refs(t *testing.T) string { t.Helper(); return y.git(t, y.remote, "for-each-ref") }

const module = "module example.com/shop\n\ngo 1.21\n"

func newYard(t *testing.T) *yard {
	t.Helper()
	y := &yard{remote: filepath.Join(t.TempDir(), "app.git"), data: t.TempDir(), landed: map[string]ports.Landing{},
		answer: func(string) string { return approve }}
	yes := func(more map[string]any) config.Feature { return config.Feature{On: true, Settings: more} }
	by := func() config.Feature { return yes(map[string]any{"provider": "yard"}) }
	to := func(name, repo string) (r config.Route) { r.Name, r.To.Repos = name, []string{repo}; return r }
	y.cfg = &config.Config{
		Routes: []config.Route{to("Shop", "acme/app"), to("Other", "acme/other")},
		Features: map[string]config.Feature{"audit": yes(nil), "tests": yes(nil), "deeper_checks": {}, "review_agent": yes(nil),
			"request": by(), "sandbox": by(), "model_choice": by()},
		Limits: config.Limits{"usd_per_run": 5, "usd_per_day": 20, "usd_per_project_day": 20},
	}
	y.git(t, ".", "init", "-q", "--bare", y.remote)
	work := filepath.Join(t.TempDir(), "work")
	y.git(t, ".", "init", "-q", work)
	y.commit(t, work, "base", map[string]string{"go.mod": module, "shop.go": "package shop\n"})
	y.git(t, work, "push", "-q", y.remote, "HEAD:refs/heads/main")
	ground = y
	return y
}

func (y *yard) commit(t *testing.T, dir, title string, files map[string]string) {
	t.Helper()
	for f, text := range files {
		f = filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	y.git(t, dir, "add", "-A")
	y.git(t, dir, "commit", "-q", "-m", title)
}

func (y *yard) record(t *testing.T, action, job string, detail any) {
	t.Helper()
	log, err := audit.Open(audit.File(y.data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("t", action, job, detail); err != nil {
		t.Fatal(err)
	}
}

// merge does what a job and a person did: a branch with the change, a merge in the given way, and the
// records of both. It returns the last commit of the branch.
func (y *yard) merge(t *testing.T, id int, way, check string, files map[string]string) string {
	t.Helper()
	key := fmt.Sprintf("T-%d", id)
	work := filepath.Join(t.TempDir(), "work")
	y.git(t, ".", "clone", "-q", "--branch", "main", y.remote, work)
	y.git(t, work, "checkout", "-q", "-b", "job")
	y.commit(t, work, key+": change", files)
	head := y.git(t, work, "rev-parse", "HEAD")
	y.git(t, work, "push", "-q", y.remote, fmt.Sprintf("HEAD:refs/pull/%d/head", id))
	y.git(t, work, "checkout", "-q", "main")
	switch way {
	case "merge":
		y.git(t, work, "merge", "-q", "--no-ff", "-m", "merge", "job")
	case "squash":
		y.commit(t, work, "between", map[string]string{fmt.Sprintf("note-%d.txt", id): "x\n"})
		y.git(t, work, "merge", "-q", "--squash", "job")
		y.git(t, work, "commit", "-q", "-m", "squashed")
		y.landed[fmt.Sprint(id)] = ports.Landing{State: "merged", Commit: y.git(t, work, "rev-parse", "HEAD"), Head: head}
	case "forward":
		y.git(t, work, "merge", "-q", "--ff-only", "job")
	}
	y.git(t, work, "push", "-q", y.remote, "main")
	y.record(t, "plan", key, map[string]any{
		"ticket": contract.Ticket{Key: key, Title: "Change", Body: "b", Author: "a", URL: "file:t"},
		"plan": contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "acme/app", Files: []string{"*.go"}}},
			AcceptanceChecks: []contract.Check{{Name: "works", Command: check}}}})
	y.record(t, "request.state", key, map[string]any{"repo": "acme/app", "url": y.url(id), "state": "merged"})
	return head
}

func (y *yard) url(id int) string {
	return fmt.Sprintf("https://git.example.com/acme/app/pulls/%d", id)
}

// drill runs the command and returns what it prints and the records "drill" of the log.
func (y *yard) drill(t *testing.T, project string) (string, []audit.Record, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	bad := command.All["drill"].Run(t.Context(), command.Env{Config: y.cfg, Data: y.data, Actor: "ada"}, []string{project})
	os.Stdout = old
	w.Close()
	out, err := io.ReadAll(r) // the text is far smaller than the buffer of a pipe
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(out), y.logged(t, "drill"), bad
}

func (y *yard) logged(t *testing.T, action string) []audit.Record {
	t.Helper()
	recs, err := audit.Read(audit.File(y.data))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(recs, func(r audit.Record) bool { return r.Action != action })
}

func only(t *testing.T, recs []audit.Record) (d Drill) {
	t.Helper()
	if len(recs) != 1 || !strings.HasPrefix(recs[0].Job, "drill:T-") || recs[0].Actor != "ada" {
		t.Fatalf("not one record of a drill: %+v", recs)
	}
	if err := json.Unmarshal(recs[0].Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// big has one place for a mistake: line 4. Without its return it would not build.
const (
	big     = "package shop\n\nfunc Big(n int) bool {\n\treturn n > 10\n}\n"
	bigTest = "package shop\n\nimport \"testing\"\n\nfunc TestBig(t *testing.T) {\n\tif Big(20) == false || Big(5) == true {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"
	weak    = "grep -q 'func Big' big.go" // a check that no mistake in the function fails
)

var bigMistake = Mistake{turned, "big.go", 4, 4}

func TestDrillCaughtByTest(t *testing.T) {
	y := newYard(t)
	y.merge(t, 1, "merge", "go test ./...", map[string]string{"big.go": big, "big_test.go": bigTest})
	out, recs, err := y.drill(t, "shop")
	if err != nil {
		t.Fatal(err)
	}
	d := only(t, recs)
	if d.Result != "caught" || d.CaughtBy != "plan: works" || d.Mistake != bigMistake {
		t.Errorf("%+v", d)
	}
	if !strings.Contains(out, "result: caught by plan: works\n") || y.asked != 0 {
		t.Errorf("the reviewer was asked %d times after a test had caught it: %s", y.asked, out)
	}
}

func TestDrillCaughtByReviewer(t *testing.T) {
	y := newYard(t)
	y.answer = func(diff string) string {
		if !strings.Contains(diff, "+\treturn n <= 10\n") {
			t.Errorf("the reviewer does not see the mistake: %s", diff)
		}
		return finding("b/big.go", 5)
	}
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	out, recs, err := y.drill(t, "Shop")
	if err != nil {
		t.Fatal(err)
	}
	if d := only(t, recs); d.Result != "caught" || d.CaughtBy != "review" || d.Mistake != bigMistake ||
		!slices.Contains(d.Steps, drillStep{"plan: works", "passed"}) {
		t.Errorf("%+v", d)
	}
	if !strings.Contains(out, "result: caught by review\n") || !strings.Contains(out, "0.25 US dollars") {
		t.Error(out)
	}
	// The money is that of the project, under a name that is no job.
	used := y.logged(t, "usage")
	var s audit.ProjectSpend
	if len(used) != 1 || used[0].Job != "drill:T-1" || json.Unmarshal(used[0].Detail, &s) != nil || s.Project != "Shop" || s.Usage.USD != 0.25 {
		t.Errorf("%+v", used)
	}
}

func TestDrillMissed(t *testing.T) {
	for name, c := range map[string]struct{ answer, note string }{
		"approved":             {approve, ""},
		"another file":         {finding("shop.go", 4), "no serious finding"},
		"far away":             {finding("big.go", 40), "no serious finding"},
		"only a minor finding": {`{"verdict":"approve","findings":[{"file":"big.go","line":4,"severity":"minor","problem":"x"}]}`, ""},
	} {
		y := newYard(t)
		y.answer = func(string) string { return c.answer }
		y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
		out, recs, err := y.drill(t, "Shop")
		if err == nil || !strings.Contains(err.Error(), "missed") {
			t.Errorf("%s: a missed mistake has to end with an error: %v", name, err)
		}
		if d := only(t, recs); d.Result != "missed" || d.CaughtBy != "" || d.Mistake != bigMistake || !strings.Contains(d.Note, c.note) || (c.note == "") != (d.Note == "") {
			t.Errorf("%s: %+v", name, d)
		}
		if !strings.Contains(out, "result: nobody caught it\n") {
			t.Errorf("%s: %s", name, out)
		}
	}
}

// The reviewer of a drill reads what the one of a job does: the mistakes that survived the checks, and
// only those of the code with the planted mistake in it.
func TestDrillShowsSurvivors(t *testing.T) {
	y := newYard(t)
	y.cfg.Features["tests"] = config.Feature{On: true, Settings: map[string]any{"mutants": true}}
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	if _, recs, _ := y.drill(t, "Shop"); only(t, recs).Result != "missed" {
		t.Error("the weak check caught the mistake")
	}
	if want := "big.go:4: n <= 10 -> n > 10: survived\n"; y.survivors != want {
		t.Errorf("the reviewer got %q instead of %q", y.survivors, want)
	}
}

func TestDrillWritesNothingToForge(t *testing.T) {
	y := newYard(t)
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	before := y.refs(t)
	for _, answer := range []string{finding("big.go", 4), approve, ""} { // caught, missed and no verdict
		y.answer = func(string) string { return answer }
		y.drill(t, "Shop")
	}
	if n := len(y.logged(t, "drill")); n != 2 || y.asked < 3 {
		t.Fatalf("%d drills came to a result, and the reviewer was asked %d times", n, y.asked)
	}
	if len(y.writes) > 0 || y.refs(t) != before {
		t.Errorf("the forge changed: %q\n%s\n%s", y.writes, before, y.refs(t))
	}

	// The control: the same look sees a request and a push.
	if _, err := y.Open(t.Context(), ports.OpenIn{}); err == nil || len(y.writes) != 1 {
		t.Error("an opened request would not be seen")
	}
	y.git(t, y.remote, "update-ref", "refs/heads/new", "refs/heads/main")
	if y.refs(t) == before {
		t.Error("a pushed branch would not be seen")
	}
}

func TestDrillNeedsPassingChange(t *testing.T) {
	y := newYard(t)
	y.merge(t, 1, "merge", "false", map[string]string{"big.go": big})
	out, recs, err := y.drill(t, "Shop")
	if err == nil || !strings.Contains(err.Error(), "does not pass without a mistake: plan: works") {
		t.Error(err)
	}
	if len(recs) != 0 || out != "" || y.asked != 0 {
		t.Errorf("a verdict: %s %+v, the reviewer was asked %d times", out, recs, y.asked)
	}
	// So does a reviewer without a usable answer.
	y = newYard(t)
	y.answer = func(string) string { return "" }
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	if out, recs, err := y.drill(t, "Shop"); err == nil || !strings.Contains(err.Error(), "no verdict") || len(recs) != 0 || out != "" {
		t.Errorf("a verdict: %v %s %+v", err, out, recs)
	}
}

func TestDrillCommand(t *testing.T) {
	for _, way := range []string{"merge", "squash", "forward"} {
		y := newYard(t)
		y.merge(t, 1, "merge", "true", map[string]string{"old.go": strings.ReplaceAll(big, "Big", "Old")})
		head := y.merge(t, 2, way, "grep -q 'n > 10' big.go", map[string]string{"big.go": big, "big_test.go": bigTest})
		y.merge(t, 3, "merge", "true", map[string]string{"README.md": "no Go\n"}) // newer, and nothing to plant in
		y.merge(t, 4, "merge", "true", map[string]string{"back.go": strings.ReplaceAll(big, "Big", "Back")})
		y.record(t, "request.state", "T-4", map[string]any{"repo": "acme/app", "url": y.url(9), "state": "merged", "reverts": true})
		out, recs, err := y.drill(t, "Shop")
		if err != nil {
			t.Fatalf("%s: %v", way, err)
		}
		if d := only(t, recs); d.Request != y.url(2) || d.Repo != "acme/app" || d.Project != "Shop" || d.Commit != head || d.Mistake != bigMistake {
			t.Errorf("%s: %+v", way, d)
		}
		for _, want := range []string{"change: T-2 " + y.url(2), head, "mistake: turned comparison in big.go:4", "caught by plan: works", "cost: "} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in %s", way, want, out)
			}
		}
	}

	y := newYard(t)
	if _, _, err := y.drill(t, "Nobody"); err == nil || !strings.Contains(err.Error(), `only: "Shop", "Other"`) {
		t.Error(err)
	}
	if _, _, err := y.drill(t, "Shop"); err == nil || !strings.Contains(err.Error(), "no merged change of Shop") {
		t.Error(err)
	}
	y.merge(t, 1, "merge", weak, map[string]string{"big.go": big})
	if _, _, err := y.drill(t, "Other"); err == nil || !strings.Contains(err.Error(), "no merged change of Other") {
		t.Error("a change of another project was taken:", err)
	}
	y.record(t, "usage", "T-1", audit.ProjectSpend{Spend: audit.Spend{Usage: contract.Usage{USD: 20, Measured: true}}, Project: "Shop"})
	if _, recs, err := y.drill(t, "Shop"); !errors.Is(err, audit.ErrLimit) && (err == nil || !strings.Contains(err.Error(), "usd_per")) || len(recs) != 0 || y.asked != 0 {
		t.Error("a limit does not hold:", err)
	}
}

const shop = `package shop

import (
	"context"
	"errors"
	"log"
	"os"
	"strconv"
)

var total int

func Count(names []string, limit int) (int, error) {
	n := 0
	for range names {
		n++
	}
	if n >= limit {
		return 0, errors.New("too many")
	}
	log.Println("counted", n)
	total = n
	return n, nil
}

func Number(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	return n, nil
}

func Clean(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := os.Remove("a"); err != nil {
		return err
	}
	err := os.Remove("b")
	if os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}
`

func TestDrillMistakes(t *testing.T) {
	pkg := map[string][]byte{"shop.go": []byte(shop)}
	every := map[int]bool{}
	for i := range strings.Split(shop, "\n") {
		every[i+1] = true
	}
	sites := mistakes("shop.go", pkg, every)
	var got []string
	for _, s := range sites {
		got = append(got, fmt.Sprintf("%s %d-%d", s.Kind, s.Line, s.To))
	}
	slices.Sort(got)
	// Not there: the line that logs, what leaves a name or an import without a use, and what leaves a
	// function without its last return.
	want := []string{
		"removed error check 28-30", "removed error check 37-39", "removed error check 44-46",
		"removed line 16-16", "removed line 22-22", "removed line 29-29", "removed line 38-38", "removed line 42-42", "removed line 45-45",
		"turned comparison 18-18", "turned comparison 28-28", "turned comparison 37-37", "turned comparison 44-44",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for kind, change := range map[string][2]string{
		turned + " 18":    {"if n >= limit {", "if n < limit {"},
		unchecked + " 28": {"\tn, err := strconv.Atoi(s)\n\tif err != nil {\n\t\treturn 0, err\n\t}\n", "\tn, _ := strconv.Atoi(s)\n"},
		unchecked + " 37": {"\tif err := os.Remove(\"a\"); err != nil {\n\t\treturn err\n\t}\n", "\tos.Remove(\"a\")\n"},
		removed + " 16":   {"\t\tn++\n", ""},
		removed + " 22":   {"\ttotal = n\n", ""},
	} {
		i := slices.IndexFunc(sites, func(s site) bool { return fmt.Sprintf("%s %d", s.Kind, s.Line) == kind })
		if i < 0 || string(sites[i].text) != strings.Replace(shop, change[0], change[1], 1) {
			t.Errorf("%s is not planted as it should be", kind)
		}
	}

	// The compiler has to take every one of them, or it and not a check would catch the mistake.
	var wg sync.WaitGroup
	for _, s := range sites {
		dir := t.TempDir()
		for f, text := range map[string]string{"go.mod": module, "shop.go": string(s.text)} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), "go", "build", "./...")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s does not build: %s", s.Mistake, out)
			}
		})
	}
	wg.Wait()

	// The last use of an import stays, also when the package has another name than its folder.
	for _, use := range []string{"\"math/rand/v2\"\n\nfunc F(n int) int {\n\tn += rand.IntN(n)", "r \"math/rand\"\n\nfunc F(n int) int {\n\tn += r.Intn(n)"} {
		text := "package shop\n\nimport " + use + "\n\tn *= 2\n\treturn n\n}\n"
		if got := mistakes("a.go", map[string][]byte{"a.go": []byte(text)}, every); len(got) != 1 || got[0].Line != 7 {
			t.Errorf("%s: %+v", text, got)
		}
	}

	// Only lines of the change count, and no generated file.
	if few := mistakes("shop.go", pkg, map[int]bool{18: true, 28: true}); len(few) != 2 || few[0].Kind != turned || few[1].Kind != turned {
		t.Errorf("%+v", few)
	}
	pkg["shop.go"] = []byte("// Code generated by x. DO NOT EDIT.\n\n" + shop)
	if made := mistakes("shop.go", pkg, every); len(made) != 0 {
		t.Errorf("%+v", made)
	}

	// Each kind gets its turn, however often another one fits.
	for i, kind := range []string{turned, unchecked, removed} {
		all := []site{{Mistake: Mistake{Kind: turned}}, {Mistake: Mistake{Kind: turned}}, {Mistake: Mistake{Kind: unchecked}}, {Mistake: Mistake{Kind: removed}}}
		first := true
		d := drill{pick: func(int) int {
			if first {
				first = false
				return i
			}
			return 0
		}}
		if s := d.choose(all); s.Kind != kind {
			t.Errorf("%s instead of %s", s.Kind, kind)
		}
	}
}
