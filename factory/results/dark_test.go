package results

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// The conditions, in the order of their lines.
var darkNames = []string{"a CI on the main branch", "a reviewer with another model than the writer", "both limits of money", "after_merge", "scenarios",
	"a request at the first try", "checked after the merge", "still good 7 days after the merge"}

// darkConfig returns new settings that meet every condition.
func darkConfig() *config.Config {
	return &config.Config{
		Connections: map[string]config.Connection{"gh": {Type: "github", Path: "a/app"}},
		Routes:      []config.Route{route("Shop", "a/app")},
		Features: map[string]config.Feature{
			"after_merge":  {On: true},
			"review_agent": {On: true},
			"tests":        {On: true, Settings: map[string]any{"scenarios": true}},
		},
		Models: map[string]config.Model{"writer": {Provider: "anthropic", Model: "m-writer"}, "reviewer": {Provider: "openai", Model: "m-reviewer"}},
		Limits: config.Limits{"usd_per_run": 5, "usd_per_day": 20},
	}
}

var darkNow = begin.Add(20 * 24 * time.Hour)

// ticket is a merged ticket. The lines of after come behind the merge.
func ticket(n int, repaired bool, at time.Time, after ...string) []audit.Record {
	url := "https://forge.example/a/app/pull/" + strconv.Itoa(n)
	lines := []string{start, plan, allowed}
	if repaired {
		lines = append(lines, `round {"repo":"a/app","refused":"x"}`)
	}
	lines = append(lines, passed, `job.opened {"result":{"requests":["`+url+`"]}}`,
		fmt.Sprintf(`request.state {"repo":"a/app","url":"%s","state":"merged","merged_at":"%s"}`, url, at.Format(time.RFC3339)))
	return tape("a-app-"+strconv.Itoa(n), append(lines, after...)...)
}

// tickets are n merged tickets that went well, 8 days before now.
func tickets(n int, now time.Time) (out []audit.Record) {
	for i := range n {
		out = append(out, ticket(i+1, false, now.Add(-8*24*time.Hour), healthy)...)
	}
	return out
}

// answers checks the answer of every condition: met, unless want has another one for its name.
func answers(t *testing.T, all []condition, want map[string]answer) {
	t.Helper()
	if len(all) != len(darkNames) {
		t.Fatalf("%d conditions", len(all))
	}
	for i, c := range all {
		w, other := want[darkNames[i]]
		if !other {
			w = met
		}
		if c.Name != darkNames[i] || c.Answer != w {
			t.Errorf("wanted %q %s, got: %s", darkNames[i], w, c)
		}
		if !strings.HasPrefix(c.String(), w.String()+" ") || c.Answer != met && (c.Next == "" || !strings.HasSuffix(c.String(), c.Next)) {
			t.Errorf("the line does not say the answer and what to do: %s", c)
		}
	}
}

func TestDarkReady(t *testing.T) {
	all := ready(tickets(20, darkNow), darkConfig(), darkNow, "Shop")
	answers(t, all, nil)
	var b strings.Builder
	if err := tell(&b, "Shop", all); err != nil || strings.Count(b.String(), "\n") != len(darkNames) {
		t.Errorf("%v:\n%s", err, b.String())
	}

	// Exactly at the targets: 16 of 20 at the first try, 19 of 20 still good.
	recs := tickets(15, darkNow)
	for i := range 4 {
		recs = append(recs, ticket(16+i, true, darkNow.Add(-Proven), healthy)...)
	}
	recs = append(recs, ticket(20, false, darkNow.Add(-Proven), broken)...)
	answers(t, ready(recs, darkConfig(), darkNow, "Shop"), nil)

	c := darkConfig()
	c.Limits = nil // the defaults hold
	answers(t, ready(tickets(20, darkNow), c, darkNow, "Shop"), nil)
}

func TestDarkEachConditionFails(t *testing.T) {
	good := tickets(20, darkNow)
	with := func(more ...[]audit.Record) []audit.Record {
		return append(slices.Clone(good), slices.Concat(more...)...)
	}
	recent := darkNow.Add(-24 * time.Hour)
	for name, c := range map[string]struct {
		condition string
		change    func(*config.Config)
		recs      []audit.Record
	}{
		"no CI": {darkNames[0], nil, with(tape("a-app-20", `autonomy.main {"repo":"a/app","id":"20","ci":"none"}`))},
		"same model": {darkNames[1], func(c *config.Config) {
			c.Models["reviewer"] = config.Model{Provider: "bedrock", Model: "m-writer"}
		}, good},
		"same model as another writer": {darkNames[1], func(c *config.Config) {
			c.Models["small"] = config.Model{Model: "m-reviewer"}
			c.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"labels": map[string]any{"easy": "small"}}}
		}, good},
		"same model as a profile": {darkNames[1], func(c *config.Config) {
			c.Models["small"] = config.Model{Model: "m-reviewer"}
			c.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"profiles": map[string]any{"easy": "small"}}}
		}, good},
		"same further model":     {darkNames[1], func(c *config.Config) { c.Further = map[string][]string{"writer": {"m-reviewer"}} }, good},
		"no reviewer":            {darkNames[1], func(c *config.Config) { delete(c.Models, "reviewer") }, good},
		"review is off":          {darkNames[1], func(c *config.Config) { c.Features["review_agent"] = config.Feature{} }, good},
		"no limit for a job":     {darkNames[2], func(c *config.Config) { c.Limits["usd_per_run"] = math.Inf(1) }, good},
		"no limit for a day":     {darkNames[2], func(c *config.Config) { c.Limits["usd_per_day"] = math.Inf(1) }, good},
		"after_merge is off":     {darkNames[3], func(c *config.Config) { c.Features["after_merge"] = config.Feature{} }, good},
		"scenarios are off":      {darkNames[4], func(c *config.Config) { c.Features["tests"] = config.Feature{On: true} }, good},
		"tests are off":          {darkNames[4], func(c *config.Config) { c.Features["tests"] = config.Feature{Settings: c.Features["tests"].Settings} }, good},
		"repaired too often":     {darkNames[5], nil, slices.Concat(tickets(15, darkNow), many(16, 5, true, darkNow.Add(-Proven), healthy))}, // 15 of 20
		"not checked":            {darkNames[6], nil, with(many(21, 2, false, recent))},                                                      // 20 of 22, and too young for the next one
		"broke after the merge":  {darkNames[7], nil, slices.Concat(tickets(18, darkNow), many(19, 2, false, darkNow.Add(-Proven), broken))},
		"was reverted after all": {darkNames[7], nil, slices.Concat(tickets(18, darkNow), many(19, 2, false, darkNow.Add(-Proven), healthy, `autonomy.revert {}`))},
	} {
		t.Run(name, func(t *testing.T) {
			conf := darkConfig()
			if c.change != nil {
				c.change(conf)
			}
			all := ready(c.recs, conf, darkNow, "Shop")
			answers(t, all, map[string]answer{c.condition: notMet})
			if err := tell(&strings.Builder{}, "Shop", all); err == nil || !strings.Contains(err.Error(), "1 not met and 0 not known") {
				t.Error(err)
			}
		})
	}
}

// many are n tickets of the same kind, with numbers from first on.
func many(first, n int, repaired bool, at time.Time, after ...string) (out []audit.Record) {
	for i := range n {
		out = append(out, ticket(first+i, repaired, at, after...)...)
	}
	return out
}

func TestDarkNineteenMergedIsNotKnown(t *testing.T) {
	few := map[string]answer{darkNames[5]: notKnown, darkNames[6]: notKnown, darkNames[7]: notKnown}
	all := ready(tickets(19, darkNow), darkConfig(), darkNow, "Shop")
	answers(t, all, few)
	if err := tell(&strings.Builder{}, "Shop", all); err == nil || !strings.Contains(err.Error(), "0 not met and 3 not known") {
		t.Error(err)
	}
	// More tickets do not help when they are not merged.
	open := slices.Concat(tickets(19, darkNow), tape("a-app-20", start, plan, allowed, passed, `job.opened {"result":{"requests":["https://forge.example/a/app/pull/20"]}}`))
	answers(t, ready(open, darkConfig(), darkNow, "Shop"), few)
	// 20 merged tickets, and one of them is too young.
	young := slices.Concat(tickets(19, darkNow), ticket(20, false, darkNow.Add(-Proven+time.Second), healthy))
	answers(t, ready(young, darkConfig(), darkNow, "Shop"), map[string]answer{darkNames[7]: notKnown})
	// Tickets that began more than 30 days ago do not count, but their checks showed a CI.
	late := begin.Add(31 * 24 * time.Hour)
	answers(t, ready(tickets(20, darkNow), darkConfig(), late, "Shop"), few)
}

func TestDarkMainCI(t *testing.T) {
	for line, want := range map[string]answer{
		`autonomy.main {"repo":"a/app","ci":"passed"}`: met,
		`autonomy.main {"repo":"a/app","ci":"failed"}`: met,
		`autonomy.main {"repo":"a/app","ci":"none"}`:   notMet,
		`autonomy.main {"repo":"a/other","ci":"none"}`: notKnown,
		healthy: met,
		broken:  met,
		`after.unclear {"repo":"a/app","before":"failed"}`:                                                                       met,
		`after.unchecked {"repo":"a/app","reason":"no check finished for the merged commit on the target branch"}`:               notMet,
		`after.unchecked {"repo":"a/app","reason":"the checks of the merged commit did not finish within 7 days"}`:               notMet,
		`after.unchecked {"repo":"a/app","reason":"this forge cannot tell the checks of a merged commit"}`:                       notKnown,
		`after.healthy {"repo":"a/app","signals":[{"kind":"http","ok":true,"detail":"x: status 200"}]}`:                          notKnown,
		`after.healthy {"repo":"a/app","signals":[{"kind":"pipeline","ok":true,"detail":"main: passed u"}]}`:                     met,
		`after.broken {"repo":"a/app","signals":[{"kind":"pipeline","ok":false,"detail":"main: failed u"}]}`:                     met,
		`after.broken {"repo":"a/app","signals":[{"kind":"http","detail":"x"},{"kind":"pipeline","detail":"main: state none"}]}`: notKnown,
		`gate.merge {}`: notKnown,
	} {
		c := darkConfig()
		recs := ticket(1, false, darkNow, line)
		if got := mainCI(recs, Of(recs, c, darkNow), c, "Shop"); got.Answer != want {
			t.Errorf("%s: %s, wanted %s", line, got, want)
		}
	}
	c := darkConfig() // every repo needs one
	c.Routes[0].To.Repos = append(c.Routes[0].To.Repos, "a/web")
	recs := tickets(1, darkNow)
	if got := mainCI(recs, Of(recs, c, darkNow), c, "Shop"); got.Answer != notKnown || !strings.Contains(got.Found, "a/web") || strings.Contains(got.Found, "a/app") {
		t.Error(got)
	}
}

// Where a program of its own chooses the model, the settings do not tell which one it is.
func TestDarkReviewerNotKnown(t *testing.T) {
	for name, change := range map[string]func(*config.Config){
		"a reviewer of its own": func(c *config.Config) {
			c.Features["review_agent"] = config.Feature{On: true, Settings: map[string]any{"provider": "exec:review"}}
		},
		"a choice of its own": func(c *config.Config) {
			c.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"provider": "exec:choose"}}
		},
		"no writer": func(c *config.Config) { delete(c.Models, "writer") },
	} {
		c := darkConfig()
		change(c)
		if got := otherReviewer(c); got.Answer != notKnown || got.Next == "" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestDarkCommand(t *testing.T) {
	data := t.TempDir()
	call := func(c *config.Config, args ...string) (string, error) {
		t.Helper()
		out, err := os.CreateTemp(t.TempDir(), "out")
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		was := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = was }()
		failed := command.All["dark"].Run(t.Context(), command.Env{Config: c, Data: data}, args)
		b, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b), failed
	}
	if _, err := call(darkConfig(), "check", "Shop"); err == nil || !strings.Contains(err.Error(), "there is no audit log here") {
		t.Errorf("without a log: %v", err)
	}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tickets(20, time.Now()) {
		if _, err := log.Append("test", r.Action, r.Job, r.Detail); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}

	for _, project := range []string{"Shop", "shop"} {
		if out, err := call(darkConfig(), "check", project); err != nil || strings.Count(out, "\n") != len(darkNames) || strings.Contains(out, "not ") {
			t.Errorf("%s: %v:\n%s", project, err, out)
		}
	}
	off := darkConfig()
	off.Features["after_merge"] = config.Feature{}
	if out, err := call(off, "check", "Shop"); err == nil || !strings.Contains(out, "not met    after_merge: it is off. Set ") {
		t.Errorf("not met: %v:\n%s", err, out)
	}
	unknown := darkConfig()
	unknown.Features["review_agent"] = config.Feature{On: true, Settings: map[string]any{"provider": "exec:review"}}
	if out, err := call(unknown, "check", "Shop"); err == nil || !strings.Contains(out, "not known  a reviewer") {
		t.Errorf("not known: %v:\n%s", err, out)
	}
	for _, args := range [][]string{nil, {"check"}, {"check", ""}, {"check", "Other"}, {"check", Unknown}, {"check", "Shop", "more"}, {"look", "Shop"}, {"check", "Shop", "--days", "9"}} {
		if out, err := call(darkConfig(), args...); err == nil || out != "" {
			t.Errorf("%q: %v:\n%s", args, err, out)
		}
	}
	if after, err := os.ReadFile(audit.File(data)); err != nil || string(before) != string(after) {
		t.Errorf("the command changed the audit log: %v", err)
	}
}

// The switch asks the same conditions as the command: a project with good numbers goes dark, and one ticket
// too many that broke something ends it for good.
func TestDarkSwitchAsksTheConditions(t *testing.T) {
	c := darkConfig()
	c.Routes[0].Mode = "dark"
	c.Features["gates"], c.Features["audit"] = config.Feature{On: true}, config.Feature{On: true}
	c.Features["tests"] = config.Feature{On: true} // the mode turns the scenarios on
	recs := tickets(20, darkNow)
	record := func(action, job string, detail any) error {
		b, err := json.Marshal(detail)
		recs = append(recs, audit.Record{Seq: len(recs) + 1, At: darkNow.Format(time.RFC3339Nano), Actor: "admin", Action: action, Job: job, Detail: b})
		return err
	}
	if open, err := autonomy.GoDark(c, 0, recs, record, darkNow); err != nil || len(open) > 0 {
		t.Fatal("a project that meets every condition cannot go dark:", open, err)
	}
	if autonomy.Darken(c, recs, darkNow); !c.Routes[0].Dark {
		t.Fatal("it is not dark")
	}

	good := len(recs)
	recs = append(recs, ticket(21, false, darkNow.Add(-Proven), broken)...)
	recs = append(recs, ticket(22, false, darkNow.Add(-Proven), broken)...)
	if autonomy.Darken(c, recs, darkNow); c.Routes[0].Dark {
		t.Error("it stays dark with 20 of 22 still good")
	}
	did, err := autonomy.Fall(c, recs, record, darkNow)
	if err != nil || len(did) != 1 || !strings.Contains(did[0], "20 of 22 (90.91 %), and the target is 95 %") {
		t.Error("the end does not name the number:", did, err)
	}
	recs = append(recs[:good:good], recs[len(recs)-1]) // the numbers are good again
	if autonomy.Darken(c, recs, darkNow); c.Routes[0].Dark {
		t.Error("it turned itself on again")
	}
}

func TestDarkOpenConditions(t *testing.T) {
	for name, x := range map[string]struct {
		change func(*config.Config)
		recs   []audit.Record
		want   []string
	}{
		"ready":              {func(*config.Config) {}, tickets(20, darkNow), nil},
		"not known":          {func(*config.Config) {}, tickets(19, darkNow), []string{"only 19 tickets", "only 19 tickets", "only 19 tickets"}},
		"a setting":          {func(c *config.Config) { c.Features["after_merge"] = config.Feature{} }, tickets(20, darkNow), []string{"after_merge: it is off. Set `features.after_merge.on: true`."}},
		"tests are off":      {func(c *config.Config) { c.Features["tests"] = config.Feature{} }, tickets(20, darkNow), []string{"scenarios: they are off"}},
		"two with this name": {func(c *config.Config) { c.Routes = append(c.Routes, route("SHOP", "a/other")) }, tickets(20, darkNow), []string{"Two projects are called"}},
	} {
		c := darkConfig()
		c.Routes[0].Mode = "dark"
		x.change(c)
		got := autonomy.OpenConditions(c, 0, x.recs, darkNow)
		if len(got) != len(x.want) {
			t.Errorf("%s: %q", name, got)
			continue
		}
		for i := range got {
			if !strings.Contains(got[i], x.want[i]) {
				t.Errorf("%s: %q does not say %q", name, got[i], x.want[i])
			}
		}
	}
}
