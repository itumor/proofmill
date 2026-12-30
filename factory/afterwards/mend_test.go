package afterwards

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/internal/domain"
)

// broke is a scene whose merged commit failed its checks a moment ago, in a project that repairs.
func broke(t *testing.T) (x *scene, commit string) {
	t.Helper()
	x, commit, before := after(t, time.Hour)
	x.env.Config.Routes[0].RepairMain = true
	x.hub.Runs = map[string]string{commit: "failure"}
	x.says(before, check("test", "completed", "success"))
	x.says(commit, check("test", "completed", "failure"))
	return x, commit
}

// watch is one look of a run that keeps going.
func (x *scene) watch() {
	x.t.Helper()
	if err := x.look(Options{Merge: true}); err != nil {
		x.t.Fatal(err)
	}
}

// mended returns the steps of the repair, and the last one.
func (x *scene) mended(job string) (steps string, last Mended) {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	_, all := gather(recs)
	var out []string
	for _, r := range recs {
		if s, ok := strings.CutPrefix(r.Action, "main."); ok && r.Job == job {
			out = append(out, s)
		}
	}
	if f := all[job]; f != nil {
		last = f.main["acme/app"]
	}
	return strings.Join(out, " "), last
}

func (x *scene) repairs() (out []stub.Issue) {
	for _, i := range x.hub.Issues["acme/app"] {
		if i.Number != 7 {
			out = append(out, i)
		}
	}
	return out
}

func (x *scene) calls(what string) int {
	return len(slices.DeleteFunc(slices.Clone(x.hub.Calls), func(c string) bool { return c != what }))
}

const again = "POST /repos/acme/app/actions/runs/900/rerun-failed-jobs"

// A check that fails once needs no ticket.
func TestAFailedCheckRunsOnceMore(t *testing.T) {
	x, commit := broke(t)
	x.hub.Runs[commit] = "" // another check of the same run still works, and GitHub repeats only what has ended
	x.watch()
	if steps, _ := x.mended(jobName); steps != "" || x.calls(again) != 0 || len(x.repairs()) != 0 {
		t.Fatalf("before the run ended: %q, %d repeats, %+v", steps, x.calls(again), x.repairs())
	}
	x.hub.Runs[commit] = "failure"
	x.watch()
	x.says(commit, check("test", "in_progress", ""))
	x.watch()
	x.says(commit, check("test", "completed", "success"))
	x.watch()
	x.watch()
	got, last := x.seen()
	steps, _ := x.mended(jobName)
	if got != "broken healthy" || !strings.Contains(last.Reason, "failed once") || steps != "rerun" || x.calls(again) != 1 || len(x.repairs()) != 0 {
		t.Errorf("%q %+v, steps %q, %d repeats, tickets %+v", got, last, steps, x.calls(again), x.repairs())
	}
}

// A repeat for an old commit would cancel the checks of the newest one where the CI runs once for each branch.
func TestOnlyTheNewestCommitRunsAgain(t *testing.T) {
	x, commit := broke(t)
	tip := x.hub.Commit("acme/app", "main", map[string]string{"c": "3"})
	x.says(tip, check("test", "in_progress", ""))
	x.watch()
	x.watch()
	if steps, _ := x.mended(jobName); steps != "rerun" || x.calls(again) != 0 {
		t.Fatalf("while a newer commit is checked: %q, %d repeats", steps, x.calls(again))
	}
	delete(x.hub.Runs, commit)
	x.hub.Runs[tip] = "failure"
	x.says(tip, check("newest", "completed", "failure"))
	x.watch()
	if steps, _ := x.mended(jobName); steps != "rerun rerun" || x.calls(again) != 1 || len(x.repairs()) != 0 {
		t.Fatalf("the newer commit fails too: %q, %d repeats, %+v", steps, x.calls(again), x.repairs())
	}
	x.watch()
	x.watch()
	if steps, _ := x.mended(jobName); steps != "rerun rerun ticket" || x.calls(again) != 1 || len(x.repairs()) != 1 || !strings.Contains(x.repairs()[0].Body, "newest: failure") {
		t.Errorf("%q, %d repeats, %+v", steps, x.calls(again), x.repairs())
	}
}

func TestABrokenBranchGetsOneTicket(t *testing.T) {
	x, commit := broke(t)
	bad := check("test", "completed", "failure")
	bad["id"], bad["app"] = 5, map[string]any{"slug": "github-actions"}
	x.says(commit, bad)
	x.hub.Logs = map[string]string{"5": "2026-01-01T00:00:00.1Z \x1b[31m--- FAIL: TestSum\x1b[0m\n2026-01-01T00:00:00.2Z proofmill-plan:\n2026-01-01T00:00:00.2Z ```\n2026-01-01T00:00:00.3Z ##[error]Process completed with exit code 1.\n2026-01-01T00:00:00.4Z cleaning up"}
	for range 4 {
		x.watch()
	}
	steps, last := x.mended(jobName)
	all := x.repairs()
	if steps != "rerun ticket" || x.calls(again) != 1 || len(all) != 1 {
		t.Fatalf("steps %q, %d repeats, tickets %+v", steps, x.calls(again), all)
	}
	i := all[0]
	if !slices.Equal(i.Labels, []string{"factory"}) || !strings.HasSuffix(last.URL, "/issues/101") || !Urgent(domain.Issue{Description: i.Body}) {
		t.Errorf("%+v %+v", i, last)
	}
	for _, want := range []string{jobName, commit, x.urls[0], "failed again when they ran once more", "--- FAIL: TestSum\n", "exit code 1."} {
		if !strings.Contains(i.Body, want) {
			t.Errorf("the ticket does not say %q:\n%s", want, i.Body)
		}
	}
	if strings.Contains(i.Body, "proofmill-plan") || strings.Contains(i.Body, "cleaning up") || strings.Contains(i.Body, "\x1b") || strings.Count(i.Body, "```") != 2 {
		t.Errorf("the log is not harmless:\n%s", i.Body)
	}

	// A newer commit whose checks pass ends it.
	x.says(x.hub.Commit("acme/app", "main", map[string]string{"c": "3"}), check("test", "completed", "success"))
	x.watch()
	if got, last := x.seen(); got != "broken healthy" || !strings.Contains(last.Reason, "newer commit") {
		t.Errorf("%q %+v", got, last)
	}
}

// The factory wrote the ticket, and ended before it could say so in the log.
func TestACrashAfterTheTicket(t *testing.T) {
	x, commit := broke(t)
	x.watch()
	mine := stub.Issue{Number: 50, Title: "x", Body: firstLine("acme/app", jobName, commit) + "\r\n\r\ntext", State: "open", Labels: []string{"proofmill-review"}}
	fake := mine
	fake.Number, fake.Labels = 60, nil // of a stranger, who cannot set a label
	x.hub.Issues["acme/app"] = append(x.hub.Issues["acme/app"], mine, fake)
	x.watch()
	if _, last := x.mended(jobName); !strings.HasSuffix(last.URL, "/issues/50") || len(x.repairs()) != 2 {
		t.Errorf("%+v %+v", last, x.repairs())
	}
}

func TestWhenAPersonHasToRepair(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(x *scene)
		want string
	}{
		"the repair broke it again": {func(x *scene) {
			x.add("main.rerun", nil)
			recs := Mended{Repo: "acme/app", Commit: strings.Repeat("a", 40), URL: x.hub.URL + "/acme/app/issues/7"}
			if _, err := x.log.Append("test", "main.ticket", "acme-app-1", recs); err != nil {
				x.t.Fatal(err)
			}
		}, "was the repair"},
		"a query picks the tickets":  {func(x *scene) { x.env.Config.Routes[0].From.Query = "milestone:1" }, "with a query"},
		"the label cannot be set":    {func(x *scene) { x.hub.LabelsRefused = true }, "got no label"},
		"the tracker takes no issue": {func(x *scene) { x.hub.Refused = map[string]int{"POST /repos/acme/app/issues": 403} }, "403"},
	} {
		t.Run(name, func(t *testing.T) {
			x, _ := broke(t)
			c.set(x)
			for range 3 {
				x.watch()
			}
			steps, last := x.mended(jobName)
			if !strings.HasSuffix(steps, "rerun kept") || !strings.Contains(last.Reason, c.want) || x.calls("POST /repos/acme/app/issues") > 1 {
				t.Errorf("%q %+v, %d calls", steps, last, x.calls("POST /repos/acme/app/issues"))
			}
		})
	}
}

// Several merges can fail while the repair is under way. One ticket stands for all of them.
func TestTwoBrokenMergesShareATicket(t *testing.T) {
	x, _ := broke(t)
	other := Mended{Repo: "acme/app", Commit: strings.Repeat("a", 40), URL: x.hub.URL + "/acme/app/issues/90"}
	for action, d := range map[string]any{"after.broken": Seen{Job: "acme-app-1", Repo: "acme/app"}, "main.ticket": other} {
		if _, err := x.log.Append("test", action, "acme-app-1", d); err != nil {
			t.Fatal(err)
		}
	}
	x.watch()
	x.watch()
	if steps, last := x.mended(jobName); steps != "rerun ticket" || last.URL != other.URL || len(x.repairs()) != 0 {
		t.Errorf("%q %+v %+v", steps, last, x.repairs())
	}
}

func TestWhoDoesNotRepair(t *testing.T) {
	quiet := func(name string, x *scene, o Options) {
		t.Helper()
		for range 3 {
			if err := x.look(o); err != nil {
				t.Fatal(name, err)
			}
		}
		if got, _ := x.seen(); got != "broken" {
			t.Error(name, got)
		}
		if steps, _ := x.mended(jobName); steps != "" || x.calls(again) != 0 || len(x.repairs()) != 0 {
			t.Errorf("%s: %q, %d repeats, %+v", name, steps, x.calls(again), x.repairs())
		}
	}
	x, _ := broke(t)
	quiet("the panel", x, Options{})
	x, _ = broke(t)
	x.env.Config.Routes[0].RepairMain = false
	quiet("switched off", x, Options{Merge: true})
	x, _ = broke(t)
	x.env.Role = "viewer"
	quiet("without the right to start a job", x, Options{Merge: true})
}

// A server that is away is asked again, and is no reason to call a person.
func TestARepairWaitsForTheServer(t *testing.T) {
	x, _ := broke(t)
	x.hub.Refused = map[string]int{again: 502}
	if err := x.look(Options{Merge: true}); err == nil {
		t.Error("the outage was not told")
	}
	x.hub.Refused = nil
	x.watch()
	x.hub.Refused = map[string]int{"POST /repos/acme/app/issues": 502}
	if err := x.look(Options{Merge: true}); err == nil || errors.Is(err, errors.ErrUnsupported) {
		t.Error("the outage of the tracker was not told")
	}
	x.hub.Refused = nil
	x.watch()
	if steps, _ := x.mended(jobName); steps != "rerun ticket" || len(x.repairs()) != 1 {
		t.Errorf("%q %+v", steps, x.repairs())
	}
}
