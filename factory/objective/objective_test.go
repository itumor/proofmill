package objective

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

func env(t *testing.T) command.Env {
	t.Helper()
	dir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	var r config.Route
	r.From.Connection, r.To.Connection, r.To.Repos = "tickets", "forge", []string{"acme/shop"}
	return command.Env{Data: t.TempDir(), Config: &config.Config{Routes: []config.Route{r},
		Connections: map[string]config.Connection{"tickets": {Type: "file", Path: dir}, "forge": {Type: "gitea", URL: "http://127.0.0.1:1"}}}}
}

func shown(t *testing.T, e command.Env, key string) string {
	t.Helper()
	var out strings.Builder
	if err := show(&out, e, key); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func has(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
}

func TestATicketFileShowsItsChecks(t *testing.T) {
	e := env(t)
	has(t, shown(t, e, "SHOP-1"), "SHOP-1  Export invoices as a CSV file\n", "expected: the accountant gets one file with all invoices\n",
		"success checks: 2, passed: 0, failed: 0, skipped: 0, not recorded: 2\n",
		"  not recorded  the file has a line for each invoice = go test ./billing -run Export\n", "an empty month gives an empty file")
	if list, err := os.ReadDir(e.Data); err != nil || len(list) != 0 {
		t.Errorf("the command wrote %v %v", list, err)
	}
}

func TestATicketWithoutChecksIsUnknown(t *testing.T) {
	got := shown(t, env(t), "SHOP-2")
	if has(t, got, "objective: unknown"); strings.Contains(got, "met") || strings.Contains(got, "passed") {
		t.Errorf("got\n%s", got)
	}
}

func TestAnUnreadablePlanIsRefusedWithTheReason(t *testing.T) {
	err := show(new(strings.Builder), env(t), "SHOP-3")
	if err == nil || !strings.Contains(err.Error(), "unreadable.yaml refused") || !strings.Contains(err.Error(), "goal") {
		t.Errorf("got %v", err)
	}
}

type record struct {
	action string
	detail any
}

func write(t *testing.T, e command.Env, job string, recs ...record) {
	t.Helper()
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if _, err := log.Append("test", r.action, job, r.detail); err != nil {
			t.Fatal(err)
		}
	}
}

func plan(title string, p contract.Plan) record {
	return record{"plan", map[string]any{"plan": p, "ticket": contract.Ticket{Title: title}}}
}

func round(repo string, evidence ...contract.Evidence) record {
	return record{"round", map[string]any{"repo": repo, "evidence": evidence}}
}

// Most tickets come from a tracker, so the log is the only place on this machine that has their plan.
func TestTheLogShowsWhatTheLastAttemptRecorded(t *testing.T) {
	e := env(t)
	p := contract.Plan{Changes: []contract.Change{{Repo: "acme/shop"}}, ExpectedResult: "one file",
		AcceptanceChecks: []contract.Check{{Name: "export", Command: "make export"}, {Name: "empty", Command: "make empty"}, {Name: "late", Command: "make late"}}}
	old := p
	old.AcceptanceChecks = []contract.Check{{Name: "dropped", Command: "false"}}
	write(t, e, "shop-9", plan("Export", old), round("acme/shop", contract.Evidence{Name: "plan: dropped", Result: "failed"}),
		plan("Export\nchange: merged\x1b[2J", p), round("acme/shop", contract.Evidence{Name: "plan: export", Result: "failed"}),
		round("acme/shop", contract.Evidence{Name: "plan: export", Result: "passed"}, contract.Evidence{Name: "plan: empty", Result: "failed"},
			contract.Evidence{Name: "late", Result: "passed"}))
	write(t, e, "shop-10", plan("Other", old))
	got := shown(t, e, "shop-9")
	has(t, got, "read from: the audit log\n", "expected: one file\n", "success checks: 3, passed: 1, failed: 1, skipped: 0, not recorded: 1\n",
		"  passed        export = make export\n", "  failed        empty = make empty\n", "  not recorded  late = make late\n")
	if strings.Contains(got, "dropped") || strings.Contains(got, "\x1b") || strings.Contains(got, "\nchange: merged") {
		t.Errorf("got\n%s", got)
	}
}

func TestChecksOfSeveralRepos(t *testing.T) {
	p := contract.Plan{Changes: []contract.Change{{Repo: "acme/api"}, {Repo: "acme/web"}},
		AcceptanceChecks: []contract.Check{{Name: "tests", Command: "make test"}, {Name: "page", Command: "make page", Repo: "acme/web"}}}
	e := env(t)
	write(t, e, "shop-9", plan("Two", p), round("acme/api", contract.Evidence{Name: "plan: tests", Result: "passed"}, contract.Evidence{Name: "plan of acme/api: tests", Result: "failed"}),
		round("acme/web", contract.Evidence{Name: "plan: tests", Result: "passed"}, contract.Evidence{Name: "plan of acme/web: page", Result: "skipped"}))
	has(t, shown(t, e, "shop-9"), "success checks: 3, passed: 1, failed: 1, skipped: 1, not recorded: 0\n",
		"  failed        acme/api: tests = make test\n", "  passed        acme/web: tests = make test\n", "  skipped       acme/web: page = make page\n")
}

func TestAnUnknownKeyIsAnError(t *testing.T) {
	e := env(t)
	write(t, e, "acme-shop-9", plan("One", contract.Plan{}))
	if err := show(new(strings.Builder), e, "9"); err == nil || !strings.Contains(err.Error(), "did you mean acme-shop-9") {
		t.Errorf("got %v", err)
	}
	for _, args := range [][]string{nil, {"a", "b"}, {"--run"}} {
		if err := command.All["objective"].Run(t.Context(), e, args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestARefusedAttemptIsNamed(t *testing.T) {
	e := env(t)
	p := contract.Plan{Changes: []contract.Change{{Repo: "acme/shop"}}, AcceptanceChecks: []contract.Check{{Name: "tests", Command: "make test"}}}
	bad := record{"round", map[string]any{"repo": "acme/shop", "refused": "refused: review", "evidence": []contract.Evidence{{Name: "plan: tests", Result: "passed"}}}}
	write(t, e, "shop-9", plan("One", p), bad)
	has(t, shown(t, e, "shop-9"), "passed: 1", "The last attempt in acme/shop was refused")
	write(t, e, "shop-9", round("acme/shop", contract.Evidence{Name: "plan: tests", Result: "passed"}))
	if got := shown(t, e, "shop-9"); strings.Contains(got, "refused") {
		t.Errorf("got\n%s", got)
	}
}

// An update from the target branch runs the checks again. When it is given up, the request stays as it was.
func TestAnUpdateThatWasGivenUpDoesNotCount(t *testing.T) {
	e := env(t)
	p := contract.Plan{Changes: []contract.Change{{Repo: "acme/shop"}}, AcceptanceChecks: []contract.Check{{Name: "tests", Command: "make test"}}}
	write(t, e, "shop-9", plan("One", p), round("acme/shop", contract.Evidence{Name: "plan: tests", Result: "passed"}),
		record{"conflict.found", nil}, round("acme/shop", contract.Evidence{Name: "plan: tests", Result: "failed"}))
	has(t, shown(t, e, "shop-9"), "failed: 1")
	write(t, e, "shop-9", record{"conflict.kept", nil})
	has(t, shown(t, e, "shop-9"), "passed: 1, failed: 0")
}

func TestEachCheckOfAPlanCounts(t *testing.T) {
	var g Goal
	g.take(contract.Plan{AcceptanceChecks: []contract.Check{{Name: "a"}, {Name: "b", Repo: "acme/web"}}}, nil)
	if len(g.Checks) != 2 || g.count(unrecorded) != 2 {
		t.Errorf("got %+v", g.Checks)
	}
	g = Goal{}
	g.take(contract.Plan{Changes: []contract.Change{{Repo: "acme/api"}, {Repo: "acme/api"}}, AcceptanceChecks: []contract.Check{{Name: "a"}}}, nil)
	if len(g.Checks) != 1 {
		t.Errorf("got %+v", g.Checks)
	}
}
