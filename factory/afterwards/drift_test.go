package afterwards

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// made is when the plans in testdata were made.
var made = time.Date(2026, 12, 28, 17, 4, 32, 0, time.UTC)

// runDrift runs the registered command in a data folder and returns what it printed.
func runDrift(t *testing.T, data string, args ...string) (string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := command.All["drift"].Run(t.Context(), command.Env{Config: &config.Config{}, Data: data}, args)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func TestDrift(t *testing.T) {
	data, add := suspectLog(t)
	drifted, clean := filepath.Join("testdata", "tofu-drift.json"), filepath.Join("testdata", "tofu-clean.json")

	out, err := runDrift(t, data, drifted)
	if err != nil || !strings.Contains(out, "local_file.page  changed outside the code: delete  planned: create") || !strings.Contains(out, "knows no merge") {
		t.Errorf("%v:\n%s", err, out)
	}
	add("request.state", "shop-1", merge("1", made.Add(-time.Hour)))
	add("request.state", "shop-1", Followed{Repo: "acme/app", State: "open"}) // no merge
	if out, err := runDrift(t, data, drifted); err != nil || !strings.Contains(out, "local_file.page") || strings.Contains(out, "knows no merge") {
		t.Errorf("%v:\n%s", err, out)
	}
	if out, err := runDrift(t, data, clean); err != nil || !strings.Contains(out, "No resource differs") || strings.Contains(out, "local_file") {
		t.Errorf("%v:\n%s", err, out)
	}

	add("request.state", "shop-2", merge("2", made.Add(time.Hour)))
	add("request.state", "shop-2", merge("3", made.Add(-2*time.Hour))) // recorded last, and not the newest
	for _, file := range []string{drifted, clean} {
		out, err := runDrift(t, data, file)
		if err == nil || !strings.Contains(out, "Old plan") || !strings.Contains(out, "2026-12-28T18:04:32Z") || strings.Contains(out, "local_file") || strings.Contains(out, "No resource") {
			t.Errorf("an old plan: %v:\n%s", err, out)
		}
	}
}

func TestDriftRefuses(t *testing.T) {
	data := t.TempDir()
	dir := t.TempDir()
	for name, c := range map[string]struct{ body, want string }{
		"no version": {`{"resource_changes":[{"address":"a.b","change":{"actions":["create"]}}]}`, "format_version"},
		"no JSON":    {"a.b will be created", "no plan in JSON form"},
		"an error":   {`{"format_version":"1.2","errored":true,"resource_changes":[{"address":"a.b","change":{"actions":["create"]}}]}`, "ended with an error"},
	} {
		file := filepath.Join(dir, "plan.json")
		if err := os.WriteFile(file, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := runDrift(t, data, file); err == nil || !strings.Contains(err.Error(), c.want) || out != "" {
			t.Errorf("%s: %v, printed %q", name, err, out)
		}
	}
	for _, args := range [][]string{nil, {"a", "b"}, {filepath.Join(dir, "missing.json")}} {
		if out, err := runDrift(t, data, args...); err == nil || out != "" {
			t.Errorf("%v: %v, printed %q", args, err, out)
		}
	}
}

// planFile writes a plan with one list of resource_drift and one of resource_changes.
func planFile(t *testing.T, timestamp, drift, changes string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plan.json")
	body := `{"format_version":"1.2",` + timestamp + `"resource_drift":[` + drift + `],"resource_changes":[` + changes + `]}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func resource(address, actions string) string {
	return `{"address":"` + address + `","change":{"actions":[` + actions + `]}}`
}

func TestDriftActions(t *testing.T) {
	file := planFile(t, "", resource("a.outside", `"update"`)+","+resource("a.same", `"no-op"`),
		strings.Join([]string{resource("a.new", `"create"`), resource("data.a.read", `"read"`), resource("a.replaced", `"delete","create"`),
			resource("a.twice", `"update"`), resource("a.twice", `"delete"`)}, ","))
	out, err := runDrift(t, t.TempDir(), file)
	if err != nil {
		t.Fatal(err)
	}
	inList := "Resources that differ from the code: 4\n" +
		"  a.outside  changed outside the code: update\n" +
		"  a.new  planned: create\n" +
		"  a.replaced  planned: delete, create\n" +
		"  a.twice  planned: update, delete\n"
	if !strings.Contains(out, inList) {
		t.Errorf("want\n%s\nin\n%s", inList, out)
	}
}

// A plan has to be newer than the merge. When the forge did not say the time of the merge, the record counts.
func TestDriftAtTheTimeOfTheMerge(t *testing.T) {
	data, add := suspectLog(t)
	add("request.state", "shop-1", merge("1", made))
	if out, err := runDrift(t, data, filepath.Join("testdata", "tofu-drift.json")); err == nil || !strings.Contains(out, "Old plan") {
		t.Errorf("made when it was merged: %v:\n%s", err, out)
	}
	data, add = suspectLog(t)
	add("request.state", "shop-1", merge("1", time.Time{}))
	for _, timestamp := range []string{`"timestamp":"2020-01-01T00:00:00Z",`, ""} {
		if out, err := runDrift(t, data, planFile(t, timestamp, "", resource("a.b", `"create"`))); err == nil || !strings.Contains(out, "Old plan") {
			t.Errorf("%q: %v:\n%s", timestamp, err, out)
		}
	}
}

func TestDriftLineIsShort(t *testing.T) {
	var all []string
	for i := range named + 2 {
		all = append(all, resource("a.b"+strconv.Itoa(i), `"create"`))
	}
	got := driftLine(planFile(t, "", "", strings.Join(all, ",")), Followed{}, nil)
	if !strings.HasPrefix(got, "12 resources differ from the code in a plan that does not say when it was made: a.b0, ") || !strings.HasSuffix(got, "a.b9, and 2 more (no merge is known, so nobody checked whether the plan is old)") {
		t.Error(got)
	}
}

// The names in a plan are text of somebody else.
func TestDriftKeepsTheTerminal(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plan.json")
	body := `{"format_version":"1.2","resource_changes":[{"address":"a.b[\"x\u001b[2J\nNo resource differs from the code.\"]","change":{"actions":["create"]}}]}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runDrift(t, t.TempDir(), file)
	if err != nil || strings.Contains(out, "\x1b") || strings.Contains(out, "\nNo resource") {
		t.Errorf("%v: %q", err, out)
	}
}

// doctor asks the plan files that the watch after a merge uses.
func TestDriftLines(t *testing.T) {
	dir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	data, add := suspectLog(t)
	add("request.state", "shop-1", Followed{Repo: "acme/new", State: "merged", MergedAt: made.Add(time.Hour)})
	file := func(name string) any { return map[string]any{"kind": "terraform_state", "ref": name} }
	targets := map[string]any{
		"acme/app": []any{file("tofu-drift.json"), map[string]any{"kind": "http", "ref": "https://shop.example.com", "expect": "ok"}},
		"acme/new": []any{file("tofu-drift.json")}, // merged after the plan
		"acme/ok":  []any{file("tofu-clean.json"), file("missing.json"), file("https://plans.example.com/shop.json")},
	}
	c := &config.Config{Dir: dir, Features: map[string]config.Feature{"after_merge": {On: true, Settings: map[string]any{"targets": targets}}}}
	got := DriftLines(c, data)
	want := []string{
		"drift of acme/app: 1 resource differs from the code in the plan of 2026-12-28T17:04:32Z: local_file.page",
		"drift of acme/new: not known, because the plan is old",
		"drift of acme/ok: none in the plan of 2026-12-28T17:04:32Z",
		"drift of acme/ok: not known: ",
	}
	if len(got) != len(want) {
		t.Fatalf("%d lines instead of %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("%q does not begin with %q", got[i], want[i])
		}
	}
	add("request.state", "shop-2", Followed{Repo: "acme/ok", State: "merged", MergedAt: made.Add(-time.Hour)})
	if got := DriftLines(c, data); got[2] != want[2] {
		t.Errorf("with a known merge: %q", got[2])
	}
	c.Features["after_merge"] = config.Feature{Settings: map[string]any{"targets": targets}}
	if got := DriftLines(c, data); len(got) != 0 {
		t.Errorf("switched off: %q", got)
	}
}
