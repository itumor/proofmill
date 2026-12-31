package results

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
)

var (
	begin = time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)
	cfg   = &config.Config{Connections: map[string]config.Connection{"gh": {Type: "github", Path: "a/app"}},
		Routes: []config.Route{route("Shop", "a/app")}, Features: map[string]config.Feature{"after_merge": {On: true}}}
)

func route(name, repo string) (r config.Route) {
	r.Name, r.From.Connection, r.To.Connection, r.To.Repos = name, "gh", "gh", []string{repo}
	return r
}

const url = "https://forge.example/a/app/pull/1"

// tape makes records from "action detail", one minute apart.
func tape(job string, lines ...string) []audit.Record {
	var out []audit.Record
	for i, l := range lines {
		action, detail, _ := strings.Cut(l, " ")
		if detail == "" {
			detail = "{}"
		}
		out = append(out, audit.Record{At: begin.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano), Action: action, Job: job, Detail: json.RawMessage(detail)})
	}
	return out
}

func one(t *testing.T, c *config.Config, now time.Time, lines ...string) *Job {
	t.Helper()
	jobs := Of(tape("a-app-1", lines...), c, now)
	if len(jobs) != 1 {
		t.Fatalf("%d jobs", len(jobs))
	}
	return jobs[0]
}

const (
	start   = `gate.start {"allow":true}`
	plan    = `plan {"plan":{"changes":[{"repo":"a/app"}]}}`
	allowed = `gate.plan {"allow":true}`
	written = `usage {"role":"writer","usage":{"input_tokens":9,"usd":1.5,"measured":true}}`
	passed  = `round {"repo":"a/app","round":0}`
	opened  = `job.opened {"result":{"requests":["` + url + `"]}}`
	merged  = `request.state {"repo":"a/app","url":"` + url + `","state":"merged","merged_at":"2027-01-04T09:00:00Z"}`
)

func TestEveryResult(t *testing.T) {
	soon, late := begin.Add(2*time.Hour), begin.Add(20*24*time.Hour)
	off := *cfg
	off.Features = map[string]config.Feature{"after_merge": {On: false}}
	solves := *cfg
	solves.Routes = []config.Route{route("Shop", "a/app")}
	solves.Routes[0].ResolveConflicts = true
	alone := *cfg
	alone.Routes = []config.Route{route("Shop", "a/app")}
	alone.Routes[0].Autonomy = "auto_now"
	done := []string{start, plan, allowed, written, passed, opened}
	drain := `job.waiting {"result":{"reason":"` + (&control.Drain{By: "otto", At: begin}).Error() + `"}}`
	with := func(more ...string) []string { return append(slices.Clone(done), more...) }
	for name, c := range map[string]struct {
		lines []string
		cfg   *config.Config
		now   time.Time
		want  Outcome
		says  string // in the note, the reason, the cause or the next step
	}{
		"at work":               {done[:4], cfg, soon, Running, ""},
		"plan to approve":       {[]string{start, plan, `approval.wanted {}`, `job.waiting {"result":{"reason":"approve it"}}`}, cfg, late, Waiting, "approve or reject"},
		"plan approved":         {[]string{start, plan, `approval.wanted {}`, `approval.answer {"approve":true,"by":"ann"}`}, cfg, late, Waiting, "Start a run"},
		"only a plan":           {[]string{start, plan, `job.planned {}`}, cfg, late, Waiting, "observe"},
		"no request wanted":     {[]string{start, plan, `job.checked {}`}, cfg, late, Waiting, "switched off"},
		"no room":               {[]string{start, `job.waiting {"result":{"reason":"limit open_requests is 1"}}`}, cfg, late, Waiting, "close some open requests"},
		"request open":          {done, cfg, late, Waiting, "merge or close it"},
		"it merges by itself":   {with(`autonomy.opened {"level":"auto_now"}`), &alone, late, Waiting, "The factory merges it"},
		"merging is locked":     {with(`autonomy.opened {"level":"auto_now"}`, `autonomy.held {"why":"merging without a person is off for this project until an admin turns it on again: x"}`), &alone, late, Waiting, "An admin turns it on again"},
		"main is broken":        {with(`autonomy.opened {"level":"auto_now"}`, `autonomy.held {"why":"merging without a person is off for this project until the checks of the main branch pass again: x"}`), &alone, late, Waiting, "goes on when its checks pass again"},
		"a protected class":     {with(`autonomy.opened {"level":"propose"}`), &alone, late, Waiting, "merge or close it"},
		"switched back":         {with(`autonomy.opened {"level":"auto_now"}`), cfg, late, Waiting, "merge or close it"},
		"request conflict":      {with(`request.state {"url":"` + url + `","state":"open","conflict":true}`), cfg, late, Waiting, "Solve it, or close"},
		"the factory solves it": {with(`request.state {"url":"` + url + `","state":"open","conflict":true}`), &solves, late, Waiting, "in its next round"},
		"it gave up":            {with(`conflict.found {"url":"`+url+`"}`, `conflict.kept {"url":"`+url+`"}`, `request.state {"url":"`+url+`","state":"open","conflict":true}`), &solves, late, Waiting, "Solve it, or close"},
		"it begins again":       {with(`conflict.kept {"url":"`+url+`"}`, `conflict.found {"url":"`+url+`"}`, `request.state {"url":"`+url+`","state":"open","conflict":true}`), &solves, late, Waiting, "in its next round"},
		"request red":           {with(`request.state {"url":"` + url + `","state":"open","ci":"failed"}`), cfg, late, Waiting, "checks of the request fail"},
		"good":                  {with(merged, `after.healthy {"repo":"a/app"}`), cfg, late, Good, ""},
		"checks to come":        {with(merged), cfg, soon, Unchecked, "still waits"},
		"nobody looked":         {with(merged), cfg, late, Unchecked, "nobody looked"},
		"check switched off":    {with(merged), &off, soon, Unchecked, "switched off"},
		"no checks":             {with(merged, `after.unchecked {"repo":"a/app","reason":"there are no checks"}`), cfg, late, Unchecked, "there are no checks"},
		"broken before":         {with(merged, `after.unclear {"repo":"a/app","reason":"it was broken before","before":"failed"}`), cfg, late, Unchecked, "broken before"},
		"broke":                 {with(merged, `after.broken {"repo":"a/app","reason":"test failed","link":"https://ci/1"}`), cfg, late, Broke, "draft a revert"},
		"broke with targets":    {with(merged, `after.broken {"repo":"a/app","signals":[{"kind":"pipeline","ok":false,"detail":"test failed"}]}`), cfg, late, Broke, "pipeline: test failed"},
		"healed":                {with(merged, `after.broken {"repo":"a/app","reason":"x"}`, `after.healthy {"repo":"a/app"}`), cfg, late, Good, ""},
		"checks once more":      {with(merged, `after.broken {"repo":"a/app"}`, `main.rerun {"repo":"a/app"}`), cfg, soon, Broke, "nobody has to do anything"},
		"a repeat that hangs":   {with(merged, `after.broken {"repo":"a/app"}`, `main.rerun {"repo":"a/app"}`), cfg, late, Broke, "draft a revert"},
		"repair under way":      {with(merged, `after.broken {"repo":"a/app"}`, `main.ticket {"repo":"a/app","url":"https://forge.example/i/9"}`), cfg, soon, Broke, "a ticket of its own"},
		"no repair possible":    {with(merged, `after.broken {"repo":"a/app","reason":"x"}`, `main.kept {"repo":"a/app","reason":"no label"}`), cfg, soon, Broke, "did not repair it: no label"},
		"draft of a revert":     {with(merged, `after.broken {"repo":"a/app"}`, `revert {"reverts":[{"url":"https://forge.example/2"}]}`), cfg, late, Broke, "Read the draft"},
		"reverted":              {with(merged, `after.broken {"repo":"a/app"}`, `revert {"reverts":[{"url":"https://forge.example/2"}]}`, `request.state {"url":"https://forge.example/2","state":"merged","reverts":true}`), cfg, late, Reverted, ""},
		"reported reverted":     {with(merged, `autonomy.revert {}`), cfg, late, Reverted, ""},
		"closed":                {with(`request.state {"url":"` + url + `","state":"closed"}`), cfg, late, Closed, ""},
		"stopped":               {[]string{start, plan, `job.refused {"result":{"reason":"refused: the worker changed nothing"}}`}, cfg, late, Stopped, "changed nothing"},
		"ticket closed later":   {[]string{start, plan, `job.refused {"result":{"reason":"refused: x"}}`, `ticket.gone {"reason":"somebody closed the ticket"}`}, cfg, late, Closed, "closed the ticket"},
		"and started again":     {[]string{start, `job.failed {}`, `ticket.gone {"reason":"somebody closed the ticket"}`, start, plan, `job.failed {"result":{"reason":"EOF"}}`}, cfg, late, Stopped, "EOF"},
		"ticket closed at work": {[]string{start, plan, `job.failed {"result":{"reason":"stopped: issue reached terminal state"}}`}, cfg, late, Closed, "closed the ticket"},
		"label taken at work":   {[]string{start, plan, `job.failed {"result":{"reason":"stopped: issue left the active states"}}`}, cfg, late, Closed, "took its label"},
		"drained":               {[]string{start, plan, drain}, cfg, late, Stopped, "the next run goes on"},
		"drained, as told":      {[]string{start, plan, strings.Replace(drain, `reason":"`, `reason":"x\nthe model is away; `, 1)}, cfg, late, Stopped, "the next run goes on"},
		"drained at a request":  {append(slices.Clone(done), start, strings.Replace(drain, `{"reason`, `{"requests":["`+url+`"],"reason`, 1)), cfg, late, Stopped, "the next run goes on"},
		"cut off":               {done[:4], cfg, late, Stopped, "the log ends"},
		"ended by a restart":    {[]string{start, plan, `job.failed {"result":{"reason":"stopped: terminated signal received"}}`}, cfg, late, Stopped, "the next run goes on"},
		"started again":         {[]string{start, `job.failed {"result":{"reason":"EOF"}}`, start, plan}, cfg, soon, Running, ""},
	} {
		t.Run(name, func(t *testing.T) {
			j := one(t, c.cfg, c.now, c.lines...)
			all := j.Note + j.Reason + j.Next
			if j.Cause != nil {
				all += j.Cause.Text
			}
			if j.Outcome != c.want || !strings.Contains(all, c.says) {
				t.Errorf("%s: %q, wanted %s with %q", j.Outcome, all, c.want, c.says)
			}
			if j.Needs() != (j.Next != "") {
				t.Errorf("%s has the next step %q", j.Outcome, j.Next)
			}
			if (j.Outcome == Stopped) != (j.Cause != nil) || j.Outcome == Stopped && j.Step == "" {
				t.Errorf("%s with step %q and cause %v", j.Outcome, j.Step, j.Cause)
			}
			if j.Project != "Shop" {
				t.Errorf("project %q", j.Project)
			}
		})
	}
}

// Every cause has a reason that the factory really writes, and lands in its group.
func TestEveryCause(t *testing.T) {
	unmeasured := `usage {"role":"writer","usage":{"usd":5}}`
	seen := map[*Cause]bool{causes["cut off"]: true} // TestEveryResult has it
	for _, c := range []struct {
		cause, state, reason string
		before               []string
	}{
		{cause: "memory", reason: "the worker ended with exit code 137"},
		{cause: "memory", reason: "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run); the worker ended with exit code 137", before: []string{unmeasured}},
		{cause: "memory", state: "refused", reason: `refused: check "test" failed with exit code 137: killed`},
		{cause: "time", reason: "the sandbox was stopped after 1800 seconds"},
		{cause: "silent", reason: "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run)", before: []string{unmeasured}},
		{cause: "worker", reason: "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run); the worker ended with exit code 1", before: []string{unmeasured}},
		{cause: "run money", reason: "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run)", before: []string{written}},
		{cause: "run money", reason: "the worker ended with exit code 1; its last call to the model failed: stopped: the job reached its spending limit"},
		{cause: "held money", reason: "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run)", before: []string{`recover {"step":"build","try":1,"cause":"the worker ended with exit code 137"}`, written}},
		{cause: "day money", reason: "stopped: today's runs used 14.10 of 10.00 US dollars (usd_per_day)"},
		{cause: "no price", reason: "stopped: a model call has no price, so the limits cannot be checked"},
		{cause: "model", reason: "the worker ended with exit code 1; its last call to the model failed: the model server answered with status 529: overloaded"},
		{cause: "server", reason: "dial tcp: lookup forge.example: no such host"},
		{cause: "login", reason: "GET /repos/a/app: 401 Unauthorized bad token"},
		{cause: "missing", reason: "the forge has no repo a/app"},
		{cause: "sandbox", reason: "the sandbox did not start: x"},
		{cause: "worker", reason: "the worker ended with exit code 1"},
		{cause: "program", reason: "provider mine: broken pipe"},
		{cause: "unread", reason: "the request is open, but its CI cannot be read: x"},
		{cause: "half", reason: "1 of 2 requests exist already, so a person has to look"},
		{cause: "ended", reason: "context canceled"},
		{cause: "ended", reason: "stopped: terminated signal received\nstopped: terminated signal received"},
		{cause: "ci", state: "refused", reason: "the CI of [x] fails, and no repair round is left"},
		{cause: "review", state: "refused", reason: `refused: check "review" failed with exit code 1: no`},
		{cause: "check", state: "refused", reason: `refused: check "test" failed with exit code 1: connection refused, 401 Unauthorized`},
		{cause: "nothing", state: "refused", reason: "refused: the worker changed nothing"},
		{cause: "outside", state: "refused", reason: `refused: "b.go" is outside the plan`},
		{cause: "class", state: "refused", reason: "refused: the change belongs to class high"},
		{cause: "size", state: "refused", reason: "refused: 40 files changed, the limit is 20"},
		{cause: "refused", state: "refused", reason: "something new"},
		{cause: "rejected", state: "refused", reason: "the plan was rejected by ann"},
		{cause: "secret", state: "refused", reason: "refused: the patch contains a private key"},
		{cause: "route", state: "refused", reason: "the CI of [x] fails, and a/app is not in the route any more, so nobody repairs it"},
		{cause: "somebody", state: "refused", reason: "somebody else changed or closed the request"},
		{cause: "not known", reason: "something new"},
		{cause: "not told"},
	} {
		if c.state == "" {
			c.state = "failed"
		}
		b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": c.reason}})
		lines := append([]string{start, plan, allowed}, c.before...)
		if len(c.before) == 0 {
			lines = append(lines, written)
		}
		j := one(t, cfg, begin.Add(time.Hour), append(lines, "job."+c.state+" "+string(b))...)
		if seen[causes[c.cause]] = true; j.Cause != causes[c.cause] {
			t.Errorf("%q: %+v, wanted %s", c.reason, j.Cause, c.cause)
		}
	}
	// Two depend on the station.
	for cause, lines := range map[string][]string{
		"plan":   {start, `job.refused {"result":{"reason":"the ticket does not say what to change"}}`},
		"policy": {`gate.start {"allow":false,"reason":"not today"}`, `job.refused {"result":{"reason":"not today"}}`},
	} {
		if j := one(t, cfg, begin.Add(time.Hour), lines...); j.Cause != causes[cause] {
			t.Errorf("%s: %+v at %s", cause, j.Cause, j.Step)
		}
		seen[causes[cause]] = true
	}
	for name, c := range causes {
		if !seen[c] {
			t.Errorf("no test for %q", name)
		}
		if !slices.Contains(Groups, c.Group) || c.Text == "" || c.Next == "" {
			t.Errorf("%q is not complete: %+v", name, c)
		}
	}
}

func TestHowATicketGotItsRequest(t *testing.T) {
	for want, lines := range map[string][]string{
		First:     {start, plan, allowed, written, passed, opened},
		Repaired:  {start, plan, allowed, `round {"round":0,"refused":"refused: x","evidence":[{}]}`, `round {"round":1}`, opened},
		Recovered: {start, plan, allowed, `recover {"step":"build","try":1,"cause":"EOF"}`, passed, opened},
		Restarted: {start, plan, `job.failed {"result":{"reason":"EOF"}}`, start, plan, allowed, passed, opened},
		Red:       {start, plan, allowed, passed, `ci {"ci":"failed"}`, `job.refused {"result":{"reason":"the CI of [x] fails, and no repair round is left","requests":["` + url + `"]}}`},
	} {
		if j := one(t, cfg, begin.Add(time.Hour), lines...); j.How != want {
			t.Errorf("%s: %s", want, j.How)
		}
	}
	if j := one(t, cfg, begin.Add(time.Hour), start, plan, `job.failed {}`); j.How != "" {
		t.Errorf("no request, but %s", j.How)
	}
}

// Whatever the log holds, every ticket has one result, and the parts add up to the whole.
func TestTheNumbersAddUp(t *testing.T) {
	lines := []string{start, `gate.start {"allow":false,"reason":"no"}`, plan, `plan {"plan":{"changes":[{"repo":"b/lib"}]}}`, `plan "text"`, allowed, `gate.plan {"wait":true}`,
		`approval.wanted {}`, `approval.answer {"approve":true}`, `approval.answer {"approve":false,"by":"ann"}`, `approval.answer 7`, written,
		`usage {"role":"writer","usage":{"usd":5}}`, `usage {"role":"planner","usage":{"usd":0.5,"estimated":true}}`, `usage {"usage":"x"}`, passed,
		`round {"round":1,"refused":"refused: x","evidence":[{}]}`, `recover {"step":"build","cause":"EOF"}`, `recover {"step":"checks","repo":"a/app","cause":"x"}`,
		`ci {"ci":"failed"}`, `ci {"ci":"passed"}`, `gate.merge {"allow":true}`, `limit {"reason":"stopped: (usd_per_day)"}`, `publish.resume {}`, opened,
		`job.opened {"result":{"requests":["` + url + `","https://forge.example/9"]}}`, `job.exists {"result":{"requests":["` + url + `"]}}`, `job.waiting {}`, `job.planned {}`,
		`job.checked {}`, `job.failed {"result":{"reason":"EOF"}}`, `job.refused {"result":{"reason":"refused: x"}}`, `job.failed []`, `job.unheard {}`, merged,
		`request.state {"url":"` + url + `","state":"closed"}`, `request.state {"url":"` + url + `","state":"open"}`, `request.state {"url":"https://forge.example/2","state":"merged","reverts":true}`,
		`after.healthy {"repo":"a/app"}`, `after.broken {"repo":"a/app"}`, `after.unclear {"repo":"a/app"}`, `after.unchecked {}`, `after.new {}`, `after.broken null`,
		`revert {"reverts":[{"url":"https://forge.example/2"}]}`, `autonomy.outcome {"repo":"a/app","id":"1","merged":true}`, `autonomy.outcome {"merged":false}`, `autonomy.revert {}`,
		`autonomy.revert {"practised":true}`, `something.new {"a":1}`, `trace {}`}
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 1))
		var recs []audit.Record
		tickets := 1 + r.IntN(40)
		for i := range 1 + r.IntN(400) {
			action, detail, _ := strings.Cut(lines[r.IntN(len(lines))], " ")
			recs = append(recs, audit.Record{At: begin.Add(time.Duration(i) * 40 * time.Minute).Format(time.RFC3339Nano), Action: action,
				Job: fmt.Sprint([]string{"a-app-", "b-lib-", "x:"}[r.IntN(3)], r.IntN(tickets)), Detail: json.RawMessage(detail)})
		}
		two := *cfg
		two.Routes = append(slices.Clone(cfg.Routes), route("Lib", "b/lib"))
		now := begin.Add(time.Duration(r.IntN(400)) * time.Hour)
		jobs := Of(recs, &two, now)
		all := Sum(jobs, now, 30, "")
		parts := []Report{all}
		tickets, usd := 0, 0.0
		for _, p := range all.Projects {
			one := Sum(jobs, now, 30, p)
			parts, tickets, usd = append(parts, one), tickets+one.Tickets, usd+one.Cost.USD
		}
		if tickets != all.Tickets || all.Tickets != len(jobs) || usd-all.Cost.USD > 1e-6 || all.Cost.USD-usd > 1e-6 {
			t.Fatalf("seed %d: the projects have %d tickets and %f dollars, all have %d of %d and %f", seed, tickets, usd, all.Tickets, len(jobs), all.Cost.USD)
		}
		for _, p := range parts {
			n, sum, how, stopped := map[Outcome]int{}, 0, 0, 0
			for _, c := range p.Counts {
				n[c.Outcome], sum = c.N, sum+c.N
			}
			for _, h := range p.How {
				how += h
			}
			for _, s := range p.Stopped {
				stopped += s.N
			}
			if sum != p.Tickets || how != p.Requested || stopped != n[Stopped] || p.Merged != n[Good]+n[Unchecked]+n[Broke]+n[Reverted] ||
				p.Good != n[Good] || p.Merged > p.Requested || p.Landed.N != p.Merged || p.Wasted.N != n[Stopped]+n[Closed] || p.Cost.N != p.Tickets {
				t.Fatalf("seed %d: the numbers do not add up: %+v", seed, p)
			}
		}
		for _, j := range jobs {
			if j.Outcome.Text() == "" || j.Needs() != (j.Next != "") {
				t.Fatalf("seed %d: %+v", seed, j)
			}
		}
	}
}

// Logs from before Auto-recover, the merge status and the check after a merge have none of their records.
func TestAnOldLog(t *testing.T) {
	recs := slices.Concat(
		tape("a-app-1", start, plan, allowed, `usage {"role":"writer","usage":{"usd":2,"measured":true}}`, passed, opened, `autonomy.outcome {"repo":"a/app","id":"1","merged":true}`),
		tape("a-app-2", start, plan, allowed, passed, opened, `autonomy.outcome {"repo":"a/app","id":"2","merged":false}`),
		tape("a-app-3", start, plan, allowed, passed, opened),
		tape("a-app-4", start, plan, allowed, `job.failed {"result":{"reason":"the worker ended with exit code 1"}}`),
		tape("a-app-5", start, plan, allowed, passed, opened, `autonomy.outcome {"repo":"a/app","id":"5","merged":true}`, `autonomy.revert {"class":"low"}`),
		tape("", `login {"user":"ann"}`),
		tape("a-app-6:0", start, `job.failed {}`), // a lesson was practised
	)
	r := Sum(Of(recs, cfg, begin.Add(24*time.Hour)), begin.Add(24*time.Hour), 30, "")
	n := map[Outcome]int{}
	for _, c := range r.Counts {
		n[c.Outcome] = c.N
	}
	if r.Tickets != 5 || r.Requested != 4 || r.Merged != 2 || r.Good != 0 || n[Unchecked] != 1 || n[Closed] != 1 || n[Waiting] != 1 || n[Stopped] != 1 || n[Reverted] != 1 ||
		r.ToRequest != (Middle{4, 240}) && r.ToRequest != (Middle{4, 270}) || r.Landed.USD != 2 || r.Landed.Each() != 1 {
		t.Errorf("%+v", r)
	}
	if r := Sum(Of(nil, cfg, begin), begin, 30, ""); r.Tickets != 0 {
		t.Errorf("an empty log has %+v", r)
	}
}

// A ticket counts in the days in which it began, and an estimate stays one.
func TestDaysAndMoney(t *testing.T) {
	jobs := Of(tape("a-app-1", start, `usage {"role":"writer","usage":{"usd":2,"estimated":true}}`, `job.failed {"result":{"reason":"EOF"}}`), cfg, begin.Add(8*24*time.Hour))
	if r := Sum(jobs, begin.Add(8*24*time.Hour), 7, ""); r.Tickets != 0 {
		t.Errorf("%+v", r)
	}
	r := Sum(jobs, begin.Add(6*24*time.Hour), 7, "shop")
	if r.Tickets != 1 || r.Wasted.USD != 2 || r.Wasted.Mark() != "estimate, not billed" || r.Landed.Each() != 0 {
		t.Errorf("%+v", r)
	}
	var b strings.Builder
	r.Text(&b)
	for _, want := range []string{"2.00 US dollars (estimate, not billed)", Is, "0 of 1", "a server gave no answer. Newest: a-app-1"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("%q is missing in:\n%s", want, b.String())
		}
	}
	both := slices.Concat(tape("a-app-1", start, `usage {"usage":{"usd":2,"estimated":true}}`), tape("a-app-2", start, `usage {"usage":{"usd":3,"measured":true}}`))
	if m := Sum(Of(both, cfg, begin), begin, 7, "").Cost.Mark(); m != "2.00 of it is an estimate, not billed" {
		t.Error(m)
	}
	if strings.Contains(b.String(), "%") {
		t.Errorf("a percentage of one ticket:\n%s", b.String())
	}
	if Share(9, 19) != "9 of 19" || Share(9, 20) != "9 of 20 (45 %)" {
		t.Error(Share(9, 19), Share(9, 20))
	}
}

func TestPeople(t *testing.T) {
	bad := tape("a-app-9\x1b[2J", start, `job.failed {"result":{"reason":"EOF"}}`)
	recs := slices.Concat(bad, tape("a-app-1", start, plan, allowed, passed, opened, merged, `after.broken {"repo":"a/app","reason":"x","link":"https://ci/1"}`), tape("a-app-2", start, plan, allowed, passed, opened, merged, `after.healthy {"repo":"a/app"}`))
	var b strings.Builder
	People(&b, Of(recs, cfg, begin.Add(time.Hour)), []string{"a-app-2"}, begin.Add(time.Hour))
	got := b.String()
	if !strings.Contains(got, "This run worked on 1 ticket: 1 merged and good.") || !strings.Contains(got, "a-app-1: merged and broke something") || !strings.Contains(got, "https://ci/1") ||
		strings.Contains(got, "\x1b") || strings.Index(got, "a-app-1") > strings.Index(got, "a-app-9") || strings.Contains(got, "a-app-2:") {
		t.Error(got)
	}
	b.Reset()
	People(&b, nil, nil, begin)
	if b.Len() > 0 {
		t.Error(b.String())
	}
}

// Nobody is asked about a request that the factory merges or whose conflict it solves. When it cannot go on, or
// says nothing for a day, somebody is.
func TestWhatTheFactoryHasInHandNeedsNobody(t *testing.T) {
	alone := *cfg
	alone.Routes = []config.Route{route("Shop", "a/app")}
	alone.Routes[0].AutoMode = true
	alone.Routes[0].Autonomy = "auto_now"
	atOnce, person := `autonomy.opened {"level":"auto_now"}`, `autonomy.opened {"level":"propose"}`
	held := func(why string) string { return `autonomy.held {"why":"` + why + `"}` }
	state := func(more string) string { return `request.state {"url":"` + url + `","state":"open",` + more + `}` }
	soon := begin.Add(2 * time.Hour)
	for name, c := range map[string]struct {
		cfg   *config.Config
		now   time.Time
		lines []string
		needs bool
	}{
		"just opened":                  {&alone, soon, []string{atOnce}, false},
		"a moment of quiet":            {&alone, soon, []string{atOnce, held("a check may still appear, so the factory waits a moment after the last new one")}, false},
		"after another merge":          {&alone, soon, []string{atOnce, held("the CI of the main branch has not finished after the merge of a-app-2")}, false},
		"a broken main branch":         {&alone, soon, []string{atOnce, held("merging without a person is off for this project until the checks of the main branch pass again: x")}, false},
		"a lock for an admin":          {&alone, soon, []string{atOnce, held("merging without a person is off for this project until an admin turns it on again: x")}, true},
		"nobody reviewed it":           {&alone, soon, []string{atOnce, held("no second model reviewed the change")}, true},
		"a day of silence":             {&alone, begin.Add(30 * time.Hour), []string{atOnce}, true},
		"red checks":                   {&alone, soon, []string{atOnce, state(`"ci":"failed"`)}, true},
		"a protected class":            {&alone, soon, []string{person}, true},
		"its conflict":                 {&alone, soon, []string{person, state(`"conflict":true`)}, false},
		"a conflict, a person merges":  {cfg, soon, []string{atOnce, state(`"conflict":true`)}, true},
		"a conflict that it gave up":   {&alone, soon, []string{atOnce, `conflict.kept {"url":"` + url + `"}`, state(`"conflict":true`)}, true},
		"a person merges in this repo": {cfg, soon, []string{atOnce}, true},
	} {
		jobs := Of(tape("a-app-1", append([]string{start, plan, allowed, written, passed, opened}, c.lines...)...), c.cfg, c.now)
		j := jobs[0]
		if got := len(Need(jobs, c.now, 7*24*time.Hour)) > 0; got != c.needs || got != (j.Next != "") || !got && (j.Outcome != Running || !strings.Contains(j.Note, "nobody has to do anything")) {
			t.Errorf("%s: %s, needs a person: %v, next %q, note %q", name, j.Outcome, got, j.Next, j.Note)
		}
	}
}

// While the factory repairs the target branch, nobody is asked. When it cannot, somebody is.
func TestARepairOfTheTargetBranchNeedsNobody(t *testing.T) {
	broken := `after.broken {"repo":"a/app","reason":"x","link":"https://ci/1"}`
	for step, needs := range map[string]bool{`main.rerun {}`: false, `main.ticket {"url":"https://forge.example/i/9"}`: false, `main.kept {"reason":"no"}`: true, `after.broken {"repo":"a/app"}`: true} {
		jobs := Of(tape("a-app-1", start, plan, allowed, passed, opened, merged, broken, step), cfg, begin.Add(2*time.Hour))
		if got := len(Need(jobs, begin.Add(2*time.Hour), 24*time.Hour)) > 0; got != needs {
			t.Errorf("%s: needs a person: %v", step, got)
		}
	}
}
