package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

func TestDoctorNamesClassesWithoutAPerson(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	with := func(block string) string {
		return configured(t, strings.Replace(spare, "    pack: [go]\n", "    pack: [go]\n"+block, 1))
	}
	doctor := func(file string) string {
		t.Helper()
		text, err := examined(t, file, data)
		if err != nil {
			t.Errorf("the choice of an admin is no problem: %v\n%s", err, text)
		}
		return text
	}
	const atOnce, who = "    autonomy: auto_now\n", "    who_decides: { network_exposure: second_review, data_deletion: second_review, ci_config: person }\n"
	if text := doctor(with(atOnce)); strings.Contains(text, "no person decides") || strings.Contains(text, "second review") {
		t.Error("control: nobody chose anything:\n" + text)
	}
	if text := doctor(with(who)); !strings.Contains(text, "note: Route 1 lets a second review decide about data_deletion, network_exposure, but the project does not merge at once, so a person merges") || strings.Contains(text, "no person decides") {
		t.Error("the choice alone merges nothing:\n" + text)
	}
	file := with(atOnce + who)
	text := doctor(file)
	if !strings.Contains(text, "note: Route 1: no person decides about data_deletion, network_exposure.") || strings.Contains(text, "ci_config") {
		t.Error("doctor does not name the classes:\n" + text)
	}

	// A class that a merge gave back to a person is not among them.
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	c := loaded(t, file)
	route := autonomy.RouteID(c, c.Routes[0])
	unit := map[string]any{"route": route, "class": "data_deletion", "level": "propose", "repo": "a/two", "id": "1", "head": "h", "server": autonomy.Server(c, c.Routes[0]), "second": map[string]any{"classes": []string{"data_deletion"}}}
	for _, r := range []struct {
		action string
		detail any
	}{{"autonomy.opened", unit}, {"autonomy.merging", unit}, {"autonomy.revert", map[string]any{"practised": false}}} {
		if _, err := log.Append("a", r.action, "J-1", r.detail); err != nil {
			t.Fatal(err)
		}
	}
	text = doctor(file)
	if !strings.Contains(text, "no person decides about network_exposure.") || !strings.Contains(text, "a person decides about data_deletion again") || !strings.Contains(text, "J-1 was taken back") {
		t.Error("doctor does not know the class that went back:\n" + text)
	}

	for name, x := range map[string]struct{ old, new, want string }{
		"the model of the writer": {"model: r }", "model: b }", "no model may decide about its own work"},
		"no model at all":         {"  reviewer: { harness: opencode, provider: openai-compatible, url: \"http://127.0.0.1:1/v1\", model: r }\n", "", "lets a second review decide, and that has no model"},
	} {
		c, err := config.Load(configured(t, strings.Replace(strings.Replace(spare, "    pack: [go]\n", "    pack: [go]\n"+atOnce+who, 1), x.old, x.new, 1)))
		if err != nil {
			t.Fatal(name, err)
		}
		if got := strings.Join(problems(t.Context(), c, t.TempDir(), true), "\n"); !strings.Contains(got, x.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The list of what waits says the same as the page of the job.
func TestTheQueueKnowsTheSecondReview(t *testing.T) {
	q := queueing(t)
	u := &autonomy.Unit{Job: "J-1", Ready: true, Siblings: 1}
	u.Route, u.Class, u.Level, u.Green = q.route(), "data_deletion", "propose", true
	say := func() string { return why(q.config, autonomy.State{}, u) }
	if got := say(); got != `class "data_deletion" always needs a person` {
		t.Error("control:", got)
	}
	u.Second = &autonomy.Second{Classes: []string{"data_deletion"}}
	if got := say(); !strings.Contains(got, "the next look at the forge makes it") {
		t.Error("before the first look:", got)
	}
	u.Held = "the second review did not say yes: harm"
	if got := say(); got != u.Held {
		t.Error("after a no:", got)
	}
	q.config.Routes[0].Autonomy = "propose"
	u.Route = q.route()
	if got := say(); !strings.Contains(got, "does not merge at once") {
		t.Error("a project that a person merges:", got)
	}
}
