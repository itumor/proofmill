package autonomy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const (
	drops = "diff --git a/db.go b/db.go\n--- a/db.go\n+++ b/db.go\n@@ -10,3 +10,4 @@ func clean() {\n \ta()\n-\tb()\n+\texec(\"DROP TABLE cache\")\n+\texec(\"DROP TABLE old\")\n \tc()\n"
	opens = "diff --git a/net.go b/net.go\n--- a/net.go\n+++ b/net.go\n@@ -1 +1 @@\n-a\n+cidr = \"0.0.0.0/0\"\n"
)

func TestPlaces(t *testing.T) {
	t.Parallel()
	show := func(diff string) (out []string) {
		for _, p := range Places([]byte(diff)) {
			side := ""
			if p.Old {
				side = " old"
			}
			out = append(out, fmt.Sprintf("%s:%d%s %s", p.File, p.Line, side, p.Class))
		}
		return out
	}
	gone := "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -5,2 +0,0 @@\n-x\n-aws_iam_role\n"
	for name, c := range map[string]struct {
		diff string
		want []string
	}{
		"control: nothing":           {safe, nil},
		"every line, not only one":   {drops, []string{"db.go:11 data_deletion", "db.go:12 data_deletion"}},
		"every file and class":       {drops + opens, []string{"db.go:11 data_deletion", "db.go:12 data_deletion", "net.go:1 network_exposure"}},
		"a removed line and a file":  {gone, []string{"old.go:0 data_deletion", "old.go:6 old identity_access"}},
		"a name counts once":         {"diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n@@ -1 +1 @@\n-a\n+b\n", []string{".github/workflows/ci.yml:0 unclassified", ".github/workflows/ci.yml:0 ci_config"}},
		"one line with two classes":  {"diff --git a/x.go b/x.go\n@@ -7 +7 @@\n-a\n+DROP TABLE users; 0.0.0.0/0\n", []string{"x.go:7 data_deletion", "x.go:7 network_exposure"}},
		"the second part of a file":  {"diff --git a/x.go b/x.go\n@@ -1 +1 @@\n-a\n+b\n@@ -90 +95,2 @@\n c\n+DROP TABLE users\n", []string{"x.go:96 data_deletion"}},
		"a line that stays as it is": {"diff --git a/x.go b/x.go\n@@ -1,2 +1,2 @@\n DROP TABLE users\n-a\n+b\n", []string{"x.go:1 data_deletion"}},
	} {
		got := show(c.diff)
		slices.Sort(got)
		slices.Sort(c.want)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if p := Places([]byte(drops))[0]; !strings.Contains(p.Text, "DROP TABLE cache") {
		t.Errorf("the place does not show its line: %+v", p)
	}
}

// second is a world whose project lets a second review decide about these classes. ask counts its questions.
type second struct {
	*world
	say   func(*Unit) (Review, error)
	look  string
	asked int
}

func secondWorld(t *testing.T, classes ...string) *second {
	w := atOnce(t)
	w.route.WhoDecides = map[string]string{}
	for _, class := range classes {
		w.route.WhoDecides[class] = config.SecondReview
	}
	return &second{world: w, say: func(u *Unit) (Review, error) { return yes(u), nil }}
}

// yes is a good answer for each place.
func yes(u *Unit) Review {
	r := Review{Patch: u.Second.Patch, Model: "acme/judge", Verdict: "yes"}
	for i, p := range u.Second.Places {
		no, undo := false, true
		r.Answers = append(r.Answers, Answer{Place: i + 1, File: p.File, Line: &p.Line, Happens: "it drops a cache", Harm: &no, Undo: &undo})
	}
	return r
}

func (w *second) put(class string, diffs ...string) string {
	w.t.Helper()
	w.n++
	id := fmt.Sprint(w.n)
	for i, diff := range diffs {
		id := id + strings.Repeat("b", i)
		w.forge.state[id] = &ports.RequestState{State: "open", Head: "h" + id, CI: "passed", Checks: []string{"build"}}
		o := ports.Opened{Job: "J-" + fmt.Sprint(w.n), Repo: "team/app", Class: class, Level: w.route.Level(class, w.conf.Protected()), Request: ports.Request{ID: id, Head: "h" + id}, Evidence: reviewedWell}
		if _, err := OpenAt(w.record, w.conf, w.route, o, []byte(diff), &contract.Origin{}); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := w.record("job.opened", "J-"+fmt.Sprint(w.n), nil); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *second) merges(id string) bool {
	w.t.Helper()
	for range 2 {
		s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.conf.Protected(), May: w.may, Now: w.now,
			Look: func(context.Context, *Unit) (string, error) { return w.look, nil },
			Second: func(_ context.Context, u *Unit) (Review, error) {
				w.asked++
				return w.say(u)
			}}
		s.Sweep(w.t.Context()) // an error of the review is in the log too
	}
	return slices.Contains(w.forge.merged, id)
}

func TestSecondReviewDecides(t *testing.T) {
	t.Parallel()
	w := secondWorld(t, "data_deletion")
	for _, class := range []string{"code", "data_deletion"} {
		w.mainIs(w.route, "passed")
		before := w.asked
		if id := w.put(class, drops); !w.merges(id) || w.asked != before+1 {
			t.Fatalf("control: a yes to every place of a change of class %s, and it did not merge after %d questions: %s", class, w.asked-before, w.held())
		}
	}
	recs, _ := w.log.Records()
	i := slices.IndexFunc(recs, func(r auditRecord) bool { return r.Action == "autonomy.merging" })
	for _, s := range []string{"second review decide about data_deletion", "acme/judge", `"line":12`, "it drops a cache", `"classes":["data_deletion"]`} {
		if !strings.Contains(string(recs[i].Detail), s) {
			t.Errorf("the record of the merge does not say %q: %s", s, recs[i].Detail)
		}
	}

	// Whatever the review does not say leaves the merge to a person, and nobody asks it a second time.
	change := func(f func(*Review)) func(*Unit) (Review, error) {
		return func(u *Unit) (Review, error) { r := yes(u); f(&r); return r, nil }
	}
	truth := true
	for name, c := range map[string]struct {
		say func(*Unit) (Review, error)
		why string
	}{
		"no":                      {change(func(r *Review) { r.Verdict = "no" }), "verdict is not yes"},
		"an error":                {func(*Unit) (Review, error) { return Review{}, errors.New("no model answers") }, "no model answers"},
		"an error after a yes":    {func(u *Unit) (Review, error) { return yes(u), errors.New("the budget is used up") }, "budget is used up"},
		"no answers":              {change(func(r *Review) { r.Answers = nil }), "no answer for db.go:11"},
		"a missing place":         {change(func(r *Review) { r.Answers = r.Answers[:1] }), "no answer for db.go:12"},
		"one place twice":         {change(func(r *Review) { r.Answers[1] = r.Answers[0] }), "answered twice"},
		"a place too many":        {change(func(r *Review) { r.Answers = append(r.Answers, Answer{Place: 3}) }), "does not exist"},
		"another line":            {change(func(r *Review) { n := 99; r.Answers[0].Line = &n }), "names another place"},
		"another file":            {change(func(r *Review) { r.Answers[0].File = "x.go" }), "names another place"},
		"no line":                 {change(func(r *Review) { r.Answers[0].Line = nil }), "names another place"},
		"no words":                {change(func(r *Review) { r.Answers[0].Happens = " " }), "does not say what happens"},
		"harm":                    {change(func(r *Review) { r.Answers[1].Harm = &truth }), "does not rule out harm in db.go:12"},
		"nothing about harm":      {change(func(r *Review) { r.Answers[1].Harm = nil }), "does not rule out harm"},
		"it cannot be taken back": {change(func(r *Review) { no := false; r.Answers[0].Undo = &no }), "can be taken back"},
		"nothing about that":      {change(func(r *Review) { r.Answers[0].Undo = nil }), "can be taken back"},
		"a finding next to a yes": {change(func(r *Review) { r.Findings = []Finding{{"db.go", 11, "a typo"}} }), "a typo"},
		"another patch":           {change(func(r *Review) { r.Patch = "0" }), "another change"},
	} {
		w := secondWorld(t, "data_deletion")
		w.say = c.say
		if id := w.put("code", drops); w.merges(id) || w.merges(id) || !strings.Contains(w.held(), c.why) || w.asked != 1 {
			t.Errorf("%s: merged %q after %d questions, held back because %q, want %q", name, w.forge.merged, w.asked, w.held(), c.why)
		}
	}

	// These wait for a person before anybody asks the review.
	for name, c := range map[string]struct {
		class, diff, why string
		do               func(*second)
	}{
		"control":                             {"code", drops, "ASKED", nil},
		"nothing is set":                      {"code", drops, "", func(w *second) { w.route.WhoDecides = nil }},
		"a second class that a person has":    {"code", drops + opens, "", nil},
		"a class of the plan without a place": {"identity_access", drops, "", func(w *second) { w.route.WhoDecides["identity_access"] = config.SecondReview }},
		"a class that is always for a person": {"code", drops + "diff --git a/policy.yaml b/policy.yaml\n@@ -1 +1 @@\n-a\n+b\n", "", func(w *second) {
			w.route.WhoDecides["factory_policy"], w.route.WhoDecides["unclassified"] = config.SecondReview, config.SecondReview
		}},
		"a picture": {"code", drops + "diff --git a/a.png b/a.png\nBinary files a/a.png and b/a.png differ\n", "", func(w *second) { w.route.WhoDecides["unclassified"] = config.SecondReview }},
		"too many places": {"code", "diff --git a/db.go b/db.go\n@@ -1 +1,101 @@\n" + strings.Repeat("+DROP TABLE x\n", maxPlaces+1), "",
			nil},
		"no merge at once": {"code", drops, "", func(w *second) { w.route.Autonomy = "auto" }},
		"the CI failed":    {"code", drops, "CI of the forge failed", func(w *second) { w.forge.state["1"].CI = "failed" }},
		"an objection":     {"code", drops, "rita asked for changes", func(w *second) { w.forge.state["1"].Against = []string{"rita"} }},
		"a new commit":     {"code", drops, "somebody pushed", func(w *second) { w.forge.state["1"].Head = "other" }},
		"the policy": {"code", drops, "freeze", func(w *second) {
			w.may = func(_, class string) ports.Decision {
				return ports.Decision{Allow: class != "data_deletion", Reason: "freeze"}
			}
		}},
		"the last look": {"code", drops, "an outsider", func(w *second) { w.look = "an outsider" }},
	} {
		w := secondWorld(t, "data_deletion")
		before := name == "nothing is set" || c.why == "" // the settings count when the request opens
		if c.do != nil && before {
			c.do(w)
		}
		id := w.put(c.class, c.diff)
		if c.do != nil && !before {
			c.do(w)
		}
		merged := w.merges(id)
		if c.why == "ASKED" {
			if !merged || w.asked != 1 {
				t.Errorf("control: merged %v after %d questions: %s", merged, w.asked, w.held())
			}
		} else if merged || w.asked != 0 || !strings.Contains(w.held(), c.why) || c.why == "" && w.held() != "" {
			t.Errorf("%s: merged %v after %d questions, held back because %q, want %q", name, merged, w.asked, w.held(), c.why)
		}
	}

	// The setting of today counts, and so does another request of the job.
	w = secondWorld(t, "data_deletion")
	id := w.put("code", drops)
	w.route.WhoDecides = nil
	if w.merges(id) || w.asked != 0 || !strings.Contains(w.held(), "a person decides about class data_deletion") {
		t.Error("an admin gave the class back to a person:", w.held())
	}
	w = secondWorld(t, "data_deletion")
	id = w.put("code", drops, drops+opens)
	merged := w.merges(id)
	recs, _ = w.log.Records()
	if u := Replay(recs, false).Units[0]; merged || w.asked != 0 || !strings.Contains(u.Held, "2 requests") {
		t.Error("the other request of the job waits for a person:", u.Held)
	}

	// A push while the review reads: its yes is for another commit.
	w = secondWorld(t, "data_deletion")
	id = w.put("code", drops)
	w.say = func(u *Unit) (Review, error) { w.forge.state[id].Head = "other"; return yes(u), nil }
	if w.merges(id) || !strings.Contains(w.held(), "somebody pushed") {
		t.Error("merged a commit that nobody reviewed:", w.held())
	}

	// A factory that ended in the middle of the question does not ask again.
	w = secondWorld(t, "data_deletion")
	id = w.put("code", drops)
	if err := w.record("autonomy.second_asked", "J-1", event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: id, Head: "h1"}); err != nil {
		t.Fatal(err)
	}
	if w.merges(id) || w.asked != 0 || !strings.Contains(w.held(), "gave no answer") {
		t.Error("a review without an end:", w.held())
	}
}

func TestSecondReviewGoesBackToPerson(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]func(w *second){
		"a broken main branch": func(w *second) { w.mainIs(w.route, "failed") },
		"a revert": func(w *second) {
			recs, _ := w.log.Records()
			if err := Revert(recs, w.record, "J-1", false); err != nil {
				t.Fatal(err)
			}
		},
		"a sample that is wrong": func(w *second) {
			if err := w.record("sample.judged", "J-1", Judged{Answer: Wrong, Kind: "other"}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		w := secondWorld(t, "data_deletion", "network_exposure")
		back := func(class string) bool {
			t.Helper()
			recs, err := w.log.Records()
			if err != nil {
				t.Fatal(err)
			}
			return Replay(recs, false).WentBack(w.conf, w.route, class) != nil
		}
		if !w.merges(w.put("code", drops)) || back("data_deletion") {
			t.Fatal(name, "control:", w.held())
		}
		wrong(w)
		if !w.locked("team/app") {
			t.Errorf("%s: the project still merges at once", name)
		}
		if err := TurnOn(w.record, w.conf, w.route, ByAdmin); err != nil {
			t.Fatal(err)
		}
		if name != "a broken main branch" {
			w.mainIs(w.route, "passed")
		}
		if !back("data_deletion") || back("network_exposure") {
			t.Errorf("%s: the classes at person are wrong: deletion %v, network %v", name, back("data_deletion"), back("network_exposure"))
		}
		asked, id := w.asked, w.put("code", drops)
		if w.merges(id) || w.asked != asked || !strings.Contains(w.held(), "until an admin chooses the second review again") {
			t.Errorf("%s: the project is on again, and that must not free the class: %s", name, w.held())
		}
		w.conf.Models = map[string]config.Model{"writer": {Model: "another"}}
		if !back("data_deletion") {
			t.Errorf("%s: another model freed the class", name)
		}
		w.conf.Models = nil
		elsewhere := w.route
		elsewhere.To.Repos = []string{"team/other"}
		for _, x := range []struct {
			r     config.Route
			class string
		}{{elsewhere, "data_deletion"}, {w.route, "network_exposure"}} {
			if err := ChooseAgain(w.record, w.conf, x.r, x.class); err != nil {
				t.Fatal(err)
			}
		}
		if !back("data_deletion") {
			t.Errorf("%s: a choice for another project or class freed it", name)
		}
		if err := ChooseAgain(w.record, w.conf, w.route, "data_deletion"); err != nil {
			t.Fatal(err)
		}
		if !w.merges(id) {
			t.Errorf("%s: control: an admin chose it again, and it does not merge: %s", name, w.held())
		}
	}

	// An exercise is no failure, and neither is the merge of a person after a no.
	w := secondWorld(t, "data_deletion")
	w.merges(w.put("code", drops))
	recs, _ := w.log.Records()
	if err := Revert(recs, w.record, "J-1", true); err != nil {
		t.Fatal(err)
	}
	w.mainIs(w.route, "passed")
	w.say = func(*Unit) (Review, error) { return Review{}, errors.New("away") }
	w.merges(w.put("code", drops))
	w.forge.state["2"].State = "merged"
	w.merges("2")
	recs, _ = w.log.Records()
	if err := Revert(recs, w.record, "J-2", false); err != nil {
		t.Fatal(err)
	}
	recs, _ = w.log.Records()
	if b := Replay(recs, false).WentBack(w.conf, w.route, "data_deletion"); b != nil {
		t.Error("locked without a merge of the factory that went wrong:", b.Why)
	}
}
