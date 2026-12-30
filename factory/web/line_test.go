package web

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

// Each case is what the router and the gates write for one job, and where the job then stands.
func TestLine(t *testing.T) {
	type rec struct {
		action string
		detail any
	}
	yes, no, wait := ports.Decision{Allow: true}, ports.Decision{Reason: "no"}, ports.Decision{Wait: true, Reason: "protected"}
	plan := map[string]any{"plan": contract.Plan{Scope: "Fix it", RiskClass: "code"}}
	good := map[string]any{"repo": "a/b", "round": 0, "files": []string{"x"}, "evidence": []contract.Evidence{{Name: "t", Result: "passed"}}}
	bad := map[string]any{"repo": "a/b", "round": 0, "files": []string{"x"}, "evidence": []contract.Evidence{{Name: "t", Result: "failed"}}, "refused": "t failed"}
	again := map[string]any{"repo": "a/b", "round": 1, "files": []string{"x"}, "evidence": []contract.Evidence{{Name: "t", Result: "passed"}}}
	outside := map[string]any{"repo": "a/b", "round": 0, "refused": "outside the plan"}
	end := func(reason string) any { return map[string]any{"result": map[string]any{"reason": reason}} }
	at := func(url, state string) rec { return rec{"request.state", map[string]any{"url": url, "state": state}} }
	back := rec{"request.state", map[string]any{"url": "u9", "state": "merged", "reverts": true}}
	open := rec{"job.opened", map[string]any{"result": map[string]any{"requests": []string{"u1"}}}}
	two := rec{"job.opened", map[string]any{"result": map[string]any{"requests": []string{"u1", "u2"}}}}
	try := func(step string, n int) any {
		return map[string]any{"step": step, "try": n, "limit": 3, "cause": "exit code 1"}
	}
	start := []rec{{"gate.start", yes}, {"plan", plan}, {"gate.plan", yes}}
	away := rec{"forge.away", map[string]any{"step": "request", "cause": "503", "until": "2026-12-30T18:00:00Z"}}
	with := func(more ...rec) []rec { return append(append([]rec{}, start...), more...) }
	for name, c := range map[string]struct {
		recs         []rec
		marks        string // p passed, f failed, n now, w waiting, h a person, - not reached
		state, group string
		rework       int
	}{
		"planning":             {start[:1], "pn-----", "running", "running", 0},
		"may not start":        {[]rec{{"gate.start", no}, {"job.refused", end("no")}}, "f------", "refused", "stopped", 0},
		"the planner fails":    {[]rec{{"gate.start", yes}, {"job.failed", end("401")}}, "pf-----", "failed", "stopped", 0},
		"building":             {start, "pppn---", "running", "running", 0},
		"the worker fails":     {with(rec{"job.failed", end("exit code 1")}), "pppf---", "failed", "stopped", 0},
		"plan only":            {with(rec{"job.planned", end("")}), "ppp----", "planned", "done", 0},
		"asked":                {[]rec{{"gate.start", yes}, {"plan", plan}, {"gate.plan", wait}, {"approval.wanted", nil}, {"job.waiting", end("protected")}}, "ppw----", "waiting", "waiting", 0},
		"approved":             {[]rec{{"gate.start", yes}, {"plan", plan}, {"gate.plan", wait}, {"job.waiting", end("protected")}, {"approval.answer", policy.Answered{Approve: true, By: "p"}}}, "ppp----", "approved", "running", 0},
		"approved, building":   {[]rec{{"gate.start", yes}, {"plan", plan}, {"gate.plan", wait}, {"job.waiting", end("protected")}, {"approval.answer", policy.Answered{Approve: true, By: "p"}}, {"gate.plan", yes}}, "pppn---", "running", "running", 0},
		"rejected":             {[]rec{{"gate.start", yes}, {"plan", plan}, {"gate.plan", wait}, {"job.waiting", end("protected")}, {"approval.answer", policy.Answered{By: "p"}}}, "ppf----", "refused", "stopped", 0},
		"patch outside":        {with(rec{"round", outside}), "pppn---", "running", "running", 0},
		"checks fail, repair":  {with(rec{"round", bad}), "pppnf--", "running", "running", 0},
		"CI fails, repair":     {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}), "pppnf--", "running", "running", 0},
		"CI repaired, waits":   {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}, rec{"round", again}), "pppppn-", "running", "running", 1},
		"repair breaks":        {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}, rec{"job.failed", end("exit code 1")}), "ppppf--", "failed", "stopped", 0},
		"checks fail, again":   {with(rec{"round", bad}, rec{"round", again}), "pppppn-", "running", "running", 1},
		"checks fail for ever": {with(rec{"round", bad}, rec{"job.refused", end("t failed")}), "ppppf--", "refused", "stopped", 0},
		"opened":               {with(rec{"round", good}, rec{"gate.merge", no}, rec{"job.opened", end("")}), "pppppph", "opened", "done", 0},
		"its CI fails":         {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}, rec{"job.refused", end("CI")}), "ppppf--", "refused", "stopped", 0},
		"merged":               {with(rec{"round", good}, rec{"job.opened", end("")}, rec{"autonomy.outcome", map[string]bool{"merged": true}}), "ppppppp", "merged", "done", 0},
		"reverted":             {with(rec{"round", good}, rec{"job.opened", end("")}, rec{"autonomy.outcome", map[string]bool{"merged": true}}, rec{"autonomy.revert", nil}), "ppppppf", "reverted", "stopped", 0},
		"practised revert":     {with(rec{"round", good}, rec{"job.opened", end("")}, rec{"autonomy.revert", map[string]bool{"practised": true}}), "pppppph", "opened", "done", 0},
		"after a crash":        {with(rec{"round", good}, rec{"job.failed", end("no forge")}, rec{"gate.start", yes}, rec{"publish.resume", nil}, rec{"job.opened", end("")}), "pppppph", "opened", "done", 0},
		"seen open":            {with(rec{"round", good}, open, at("u1", "open")), "pppppph", "opened", "done", 0},
		"seen merged":          {with(rec{"round", good}, open, at("u1", "open"), at("u1", "merged")), "ppppppp", "merged", "done", 0},
		"seen closed":          {with(rec{"round", good}, open, at("u1", "closed")), "ppppppf", "closed", "done", 0},
		"opened again":         {with(rec{"round", good}, open, at("u1", "closed"), at("u1", "open")), "pppppph", "opened", "done", 0},
		"one of two merged":    {with(rec{"round", good}, two, at("u1", "merged"), at("u2", "open")), "pppppph", "opened", "done", 0},
		"one of two unknown":   {with(rec{"round", good}, two, at("u1", "merged")), "pppppph", "opened", "done", 0},
		"one counted already":  {with(rec{"round", good}, two, rec{"autonomy.outcome", map[string]bool{"merged": true}}, at("u1", "merged"), at("u2", "open")), "pppppph", "opened", "done", 0},
		"one of two closed":    {with(rec{"round", good}, two, at("u1", "merged"), at("u2", "closed")), "ppppppf", "closed", "done", 0},
		"both merged":          {with(rec{"round", good}, two, at("u1", "merged"), at("u2", "merged")), "ppppppp", "merged", "done", 0},
		"taken back":           {with(rec{"round", good}, open, at("u1", "merged"), back), "ppppppf", "reverted", "stopped", 0},
		"merged, a new run":    {with(rec{"round", good}, open, at("u1", "merged"), rec{"gate.start", yes}), "pn-----", "running", "running", 0},
		"planner again":        {[]rec{{"gate.start", yes}, {"recover", try("plan", 1)}}, "pn-----", "running", "running", 0},
		"planner done":         {[]rec{{"gate.start", yes}, {"recover", try("plan", 1)}, {"plan", plan}}, "ppn----", "running", "running", 0},
		"writer again":         {with(rec{"recover", try("build", 1)}), "pppn---", "running", "running", 0},
		"reviewer again":       {with(rec{"recover", try("checks", 1)}), "pppnn--", "running", "running", 0},
		"checks fail, try":     {with(rec{"round", bad}, rec{"recover", try("checks", 1)}), "pppnf--", "running", "running", 0},
		"CI fails, then build": {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}, rec{"recover", try("checks", 1)}, rec{"recover", try("build", 2)}), "pppn---", "running", "running", 0},
		"forge again":          {with(rec{"round", good}, rec{"recover", try("request", 1)}), "pppppn-", "running", "running", 0},
		"forge away":           {with(rec{"round", good}, away), "pppppn-", "running", "running", 0},
		"forge back":           {with(rec{"round", good}, rec{"ci", map[string]any{"ci": "failed"}}, away, rec{"forge.back", nil}), "pppnf--", "running", "running", 0},
		"no try is left":       {with(rec{"recover", try("build", 3)}, rec{"job.failed", end("exit code 1 (no try is left, 3 of 3 are used)")}), "pppf---", "failed", "stopped", 0},
		"a new plan":           {with(rec{"round", outside}, rec{"replan", map[string]any{"plan": 1, "limit": 2, "cause": "x"}}), "pn-----", "running", "running", 0},
		"stopped, ticket gone": {with(rec{"round", bad}, rec{"job.refused", end("t failed")}, rec{"ticket.gone", ports.Decision{Reason: "somebody closed the ticket"}}), "ppppf--", "closed", "done", 0},
		"ticket gone at work":  {with(rec{"job.failed", end("stopped: issue reached terminal state")}), "pppf---", "closed", "done", 0},
		"a new run":            {with(rec{"round", bad}, rec{"job.refused", end("x")}, rec{"gate.start", yes}), "pn-----", "running", "running", 0},
	} {
		t.Run(name, func(t *testing.T) {
			log, err := audit.Open(audit.File(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range c.recs {
				if _, err := log.Append("x", r.action, "J-1", r.detail); err != nil {
					t.Fatal(err)
				}
			}
			recs, _ := log.Records()
			list := rows(recs)
			if len(list) != 1 {
				t.Fatal(len(list), "jobs")
			}
			marks := ""
			for _, m := range list[0].Marks {
				marks += map[string]string{"": "-", "passed": "p", "failed": "f", "now": "n", "waiting": "w", "person": "h"}[m.State]
			}
			if j := list[0]; marks != c.marks || j.State != c.state || j.Group() != c.group || j.Rework() != c.rework {
				t.Errorf("%s %s %s, %d again; want %s %s %s, %d", marks, j.State, j.Group(), j.Rework(), c.marks, c.state, c.group, c.rework)
			}
		})
	}
}

// The text of a plan can fill half a page, so a list shows the title of the ticket. Nothing gets lost: the page
// of the job has both, and a search finds both.
func TestTheListShowsTheTitleOfTheTicket(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	plan := contract.Plan{Scope: "Escape the ampersand in total.html", RiskClass: "code"}
	p.s.log.Append("x", "gate.start", "J-9", ports.Decision{Allow: true})
	p.s.log.Append("x", "plan", "J-9", map[string]any{"plan": plan, "ticket": contract.Ticket{Key: "J-9", Title: "Repair <the> total"}})
	_, list := p.get(c, "/?q=ampersand")
	if !strings.Contains(list, `<span class="scope">Repair &lt;the&gt; total</span>`) {
		t.Error("the list:", list)
	}
	if _, page := p.get(c, "/job?key=J-9"); !strings.Contains(page, "Repair &lt;the&gt; total") || !strings.Contains(page, plan.Scope) {
		t.Error("the page of the job:", page)
	}
	p.s.log.Append("x", "gate.start", "J-8", ports.Decision{Allow: true})
	p.s.log.Append("x", "plan", "J-8", map[string]any{"plan": contract.Plan{Scope: "from an old log"}})
	if _, list := p.get(c, "/?q=J-8"); !strings.Contains(list, "from an old log") {
		t.Error("control, a record without a title:", list)
	}
}

// People have to see that the factory tries again, how often, and why.
func TestTriesAreShown(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	page := func(path string) string {
		resp, err := c.Get(p.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	add := func(action string, detail any) { p.s.log.Append("x", action, "J-1", detail) }
	try := func(step string, n int, cause string) {
		add("recover", map[string]any{"step": step, "repo": "a/b", "try": n, "limit": 3, "cause": cause})
	}
	add("gate.start", ports.Decision{Allow: true})
	try("plan", 1, "the model server <b>does</b> not answer")
	for _, path := range []string{"/", "/job?key=J-1"} {
		if got := page(path); !strings.Contains(got, "Try 1 of 3, because this failed: the model server &lt;b&gt;does&lt;/b&gt; not answer") {
			t.Errorf("%s does not show the try:\n%s", path, got)
		}
	}
	add("gate.plan", ports.Decision{Allow: true})
	add("round", map[string]any{"repo": "a/b", "files": []string{"x"}})
	add("ci", map[string]any{"repo": "a/b", "ci": "failed"})
	try("checks", 2, "the CI of the request fails")
	if got := page("/"); !strings.Contains(got, "The writer repairs the change, try 2 of 3, because this failed: the CI of the request fails") {
		t.Error("the page does not show the repair:\n", got)
	}
	add("round", map[string]any{"repo": "a/b", "round": 1, "files": []string{"x"}, "same": true})
	got := page("/job?key=J-1")
	if strings.Contains(got, "because this failed: the CI") || !strings.Contains(got, "were not repeated") || !strings.Contains(got, "try 1 of 3 at Plan, because this failed") {
		t.Error("the page of the job is wrong after the repair:\n", got)
	}
}

// The page says that the job waits, for whom and until when, and stops saying it when the forge is back.
func TestThePageSaysThatTheForgeIsAway(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	add := func(action string, detail any) { p.s.log.Append("x", action, "J-1", detail) }
	shows := func(want bool) {
		t.Helper()
		for _, path := range []string{"/", "/job?key=J-1"} {
			_, page := p.get(c, path)
			page, _, _ = strings.Cut(page, "<h2>Records</h2>")
			if strings.Contains(page, "Waits for the forge, until 18:00 UTC at the latest: GET /pulls/1: 503 &lt;b&gt;") != want {
				t.Errorf("%s: want the wait shown: %v\n%s", path, want, page)
			}
		}
	}
	add("gate.start", ports.Decision{Allow: true})
	add("gate.plan", ports.Decision{Allow: true})
	add("round", map[string]any{"repo": "a/b", "files": []string{"x"}})
	shows(false)
	add("forge.away", map[string]any{"step": "request", "cause": "GET /pulls/1: 503 <b>", "until": "2026-12-30T18:00:00Z"})
	shows(true)
	add("forge.back", map[string]any{"step": "request"})
	shows(false)
}

// The conflict, its files, each try and the end, also after a later run of the job.
func TestConflictsAreShown(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	page := func(path string) string {
		resp, err := c.Get(p.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	add := func(action string, detail any) { p.s.log.Append("x", action, "J-1", detail) }
	opened := func(reason string) {
		add("job.opened", map[string]any{"result": map[string]any{"requests": []string{"http://forge/a/b/pulls/1"}, "reason": reason}})
	}
	found := router.Conflict{Repo: "a/b", URL: "http://forge/a/b/pulls/1", Files: []string{"web/<b>.go"}}
	add("gate.start", ports.Decision{Allow: true})
	opened("")
	if got := page("/job?key=J-1"); strings.Contains(got, "Merge conflicts") {
		t.Error("control: there was no conflict:\n", got)
	}
	add("gate.start", ports.Decision{Allow: true})
	add("publish.resume", nil)
	add("conflict.found", found)
	add("recover", map[string]any{"step": "conflict", "repo": "a/b", "try": 1, "limit": 3, "cause": "the request has a merge conflict"})
	add("recover", map[string]any{"step": "conflict", "repo": "a/b", "try": 2, "limit": 3, "cause": "the writer left a conflict mark"})
	if got := page("/"); !strings.Contains(got, "The factory solves a merge conflict") {
		t.Error("the queue does not say what happens:\n", got)
	}
	found.By = "writer"
	add("conflict.solved", found)
	opened("")
	add("gate.start", ports.Decision{Allow: true})
	add("publish.resume", nil)
	found.Reason = "no try is left"
	add("conflict.kept", found)
	opened("a person has to solve the merge conflict: no try is left")
	got := page("/job?key=J-1")
	for _, want := range []string{"does not fit the request", "<code>web/&lt;b&gt;.go</code>", "Try 1 of 3", "Try 2 of 3", "the writer left a conflict mark",
		"Solved by the writer", "A person has to solve it", "<dt>Reason</dt><dd>a person has to solve the merge conflict: no try is left", "<dd>opened,"} {
		if !strings.Contains(got, want) {
			t.Errorf("the page lacks %q:\n%s", want, got)
		}
	}
}

// An open page asks every few seconds. That costs nothing until there is news, and leaves no record.
func TestLive(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	ask := func(path, tag string) (int, string) {
		req, _ := http.NewRequest("GET", p.URL+path, nil)
		req.Header.Set("If-None-Match", tag)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("ETag")
	}
	before, _ := p.s.log.Records()
	code, tag := ask("/", "")
	if code != 200 || tag == "" {
		t.Fatal(code, tag)
	}
	if code, _ := ask("/", tag); code != 304 {
		t.Error("nothing happened, but the answer is", code)
	}
	if after, _ := p.s.log.Records(); len(after) != len(before) {
		t.Error("looking wrote to the audit log")
	}
	p.s.log.Append("x", "gate.start", "J-1", ports.Decision{Allow: true})
	code, tag = ask("/", tag)
	if code != 200 {
		t.Error("a new job is not shown:", code)
	}
	// A person who lost the role must not learn that nothing changed.
	p.writePolicy("2", strings.Replace(people, "vera@", "gone@", 1))
	if code, _ := ask("/", tag); code != 403 {
		t.Error("a removed person gets", code)
	}
	_, script := p.get(c, "/live.js")
	if regexp.MustCompile(`(?i)(inner|outer)HTML\s*=[^=]|insertAdjacentHTML|document\.write|eval`).MatchString(script) || !strings.Contains(script, "replaceChildren") {
		t.Error("the script must not write text as HTML")
	}
}

func TestSetupShowsNoSecret(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	c.Connections = map[string]config.Connection{"forge": {Type: "gitea", URL: "https://user:SECRET1@git.example.com/SECRET2?x=SECRET3", Token: "SECRET4", CAFile: "SECRET5"}}
	c.Models = map[string]config.Model{"writer": {Provider: "anthropic", Model: "m-1", Harness: "opencode", Key: "SECRET6", URL: "https://SECRET7"}}
	c.Features["memory"] = config.Feature{On: true, Settings: map[string]any{"provider": "exec:x", "token": "SECRET8"}}
	r := config.Route{}
	r.From.Connection, r.To.Connection, r.To.Repos, r.Autonomy = "forge", "forge", []string{"team/app"}, "auto"
	c.Routes = []config.Route{r}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	for _, path := range []string{"/setup", "/autonomy", "/", "/cost", "/log"} {
		code, page := p.get(vera, path)
		if code != 200 || strings.Contains(page, "SECRET") {
			t.Errorf("%s: %d %s", path, code, page)
		}
	}
	if _, page := p.get(vera, "/setup"); !strings.Contains(page, "git.example.com") || !strings.Contains(page, "m-1") || !strings.Contains(page, "team/app") {
		t.Error("control:", page)
	}
}

func TestLongLog(t *testing.T) {
	p := newPanel(t)
	for i := range 250 {
		p.s.log.Append("x", "gate.start", fmt.Sprintf("J-%03d", i), ports.Decision{Allow: true})
	}
	c, _, _ := p.login("vera@example.com", nil, nil)
	for path, want := range map[string]int{"/": 100, "/?page=3": 50, "/?page=99": 50, "/?page=-1": 100, "/?page=x": 100, "/?q=j-24": 10, "/?show=done": 0, "/log?action=gate.start&page=3": 50, "/log?job=J-007": 1} {
		code, page := p.get(c, path)
		if n := strings.Count(page, `<tr class="`) + strings.Count(page, `<details id="r`); code != 200 || n != want {
			t.Errorf("%s: %d, %d lines, want %d", path, code, n, want)
		}
	}
	if _, page := p.get(c, "/log?"+url.Values{"job": {"J-007"}}.Encode()); !strings.Contains(page, "records, none changed") {
		t.Error(page)
	}
}

func TestCostChart(t *testing.T) {
	today := time.Date(2026, 3, 31, 5, 0, 0, 0, time.UTC)
	c := costChart(map[string]*spend{"2026-03-31": {USD: 12}, "2026-03-30": {USD: .001}, "2026-01-01": {USD: 999}}, today, 20)
	last, tiny := c.Bars[days-1], c.Bars[days-2]
	if last.Day != "2026-03-31" || !last.Label || last.H < 50 || last.Y < 0 || last.Y+last.H != c.Base {
		t.Errorf("%+v", last)
	}
	if tiny.H < 2 || c.Bars[0].H != 0 {
		t.Errorf("a little is not nothing: %+v, and nothing is nothing: %+v", tiny, c.Bars[0])
	}
	if c.LimitY <= 0 || c.LimitY >= last.Y || len(c.Ticks) < 3 || len(c.Ticks) > 7 {
		t.Errorf("limit %d above %d, ticks %+v", c.LimitY, last.Y, c.Ticks)
	}
	if c := costChart(map[string]*spend{"2026-03-31": {USD: 1}}, today, 20); c.LimitY != 0 {
		t.Error("a limit far away squeezes the bars")
	}
	if c := costChart(map[string]*spend{"2026-03-31": {USD: 12}}, today, math.Inf(1)); c.LimitY != 0 || c.Bars[days-1].H < 50 {
		t.Errorf("no limit: %+v", c)
	}
	if c := costChart(nil, today, 20); len(c.Bars) != days || len(c.Ticks) != 0 {
		t.Errorf("%+v", c)
	}
}

func TestAutonomyPage(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	r := config.Route{Autonomy: map[string]any{"default": "shadow", "secrets": "auto"}}
	r.To.Repos = []string{"team/app"}
	c.Routes = []config.Route{r}
	key := autonomy.Key{Route: autonomy.RouteID(c, r), Class: "code"}
	for i, would := range []bool{true, false} {
		job, id := fmt.Sprintf("J-%d", i), fmt.Sprint(i)
		p.s.log.Append("x", "autonomy.opened", job, autonomy.Opened{Key: key, Level: "shadow", Repo: "team/app", ID: id, Head: "h", Green: true})
		p.s.log.Append("x", "job.opened", job, nil)
		p.s.log.Append("x", "autonomy.decision", job, map[string]any{"route": key.Route, "repo": "team/app", "id": id, "head": "h", "would_merge": would})
	}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	_, page := p.get(vera, "/autonomy")
	for _, want := range []string{"J-0</a></th><td>code</td>\n<td>would merge</td>", "J-1</a></th><td>code</td>\n<td>would leave it to a person</td>", "<td>never, a person merges</td>", "0 of 20"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
}
