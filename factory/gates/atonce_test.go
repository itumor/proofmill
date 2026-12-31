package gates

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

// tells is a tracker that knows the text of its tickets, and mute is one that does not.
type mute struct{ ports.Intake }
type tells struct {
	mute
	text *string
}

func (t tells) TextNow(context.Context, contract.Ticket) (string, error) {
	if *t.text == "" {
		return "", errors.New("the tracker does not answer")
	}
	return *t.text, nil
}

// guard is a forge whose answers can change between two questions.
type guard struct {
	ports.Forge
	writers  []string
	states   []ports.RequestState // the last one stays
	approver string
	refuses  error
	approved []string
}

func (g *guard) Server() string                               { return "https://git.example.com" }
func (g *guard) Base(context.Context, string) (string, error) { return "main", nil }
func (g *guard) MayWrite(_ context.Context, _, who string) (bool, error) {
	return strings.Contains(" "+strings.Join(g.writers, " ")+" ", " "+who+" "), nil
}
func (g *guard) State(context.Context, string, string) (st ports.RequestState, err error) {
	if st = g.states[0]; len(g.states) > 1 {
		g.states = g.states[1:]
	}
	return st, nil
}
func (g *guard) Approve(_ context.Context, _, _, head string) (string, error) {
	g.approved = append(g.approved, head)
	return g.approver, g.refuses
}
func (g *guard) MainCI(context.Context, string, string) (string, string, error) {
	return "passed", "", nil
}

var labeled = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func unit() *autonomy.Unit {
	u := &autonomy.Unit{Job: "J-1", Siblings: 1, Ready: true, Checks: []string{"ci"}}
	u.Repo, u.ID, u.Head, u.Green, u.Review, u.Class = "acme/app", "7", "h1", true, "passed", "code"
	u.Origin = &contract.Origin{Server: "https://git.example.com", People: []string{"ann", "bob"}, Text: "t1", Labeled: labeled}
	return u
}

func TestTheLastQuestion(t *testing.T) {
	text, kind := "", ""
	ports.Register("intake", "asked", func(ports.Env) (ports.Intake, error) {
		if kind == "mute" {
			return mute{}, nil
		}
		return tells{text: &text}, nil
	})
	env := ports.Env{Config: &config.Config{Features: map[string]config.Feature{"intake": {On: true, Settings: map[string]any{"provider": "asked"}}}}}
	good := ports.RequestState{State: "open", Head: "h1", CI: "passed", Base: "main", Checks: []string{"ci"}}
	and := func(change func(*ports.RequestState)) ports.RequestState { st := good; change(&st); return st }

	for name, c := range map[string]struct {
		change func(*autonomy.Unit, *guard)
		text   string // of the ticket now; "t1" when empty
		want   string // empty: it merges
		asked  bool   // the second account was asked for its approval
	}{
		"all is well":               {asked: true},
		"with a second account":     {change: func(_ *autonomy.Unit, g *guard) { g.approver = "robot" }, asked: true},
		"an author from outside":    {change: func(_ *autonomy.Unit, g *guard) { g.writers = []string{"bob"} }, want: "ann wrote a part of the ticket or set its label, and may not write"},
		"an editor from outside":    {change: func(_ *autonomy.Unit, g *guard) { g.writers = []string{"ann"} }, want: "bob wrote a part of the ticket or set its label, and may not write"},
		"a text changed later":      {text: "t2", want: "was changed after the job had read it"},
		"a tracker that is down":    {text: "-", want: "error: the tracker does not answer"},
		"a tracker that cannot say": {text: "mute", want: "cannot say what the ticket says now"},
		"no origin in the log":      {change: func(u *autonomy.Unit, _ *guard) { u.Origin = nil }, want: "does not say where the text"},
		"nobody vouches":            {change: func(u *autonomy.Unit, _ *guard) { u.Origin.Why = "Jira cannot tell" }, want: "nobody can vouch for the text of the ticket: Jira cannot tell"},
		"an origin without people":  {change: func(u *autonomy.Unit, _ *guard) { u.Origin.People = nil }, want: "does not say who wrote the ticket"},
		"an origin without a label": {change: func(u *autonomy.Unit, _ *guard) { u.Origin.Labeled = time.Time{} }, want: "does not say who wrote the ticket"},
		"the same name elsewhere":   {change: func(u *autonomy.Unit, _ *guard) { u.Origin.Server = "https://other.example.com" }, want: "on another server"},
		"another branch":            {change: func(_ *autonomy.Unit, g *guard) { g.states[0].Base = "release" }, want: "merges into release and not into main"},
		"a check of this moment": {change: func(_ *autonomy.Unit, g *guard) { g.states[0].Checks = []string{"ci", "scan"} },
			want: "a new check appeared"},
		"a push before the approval": {change: func(_ *autonomy.Unit, g *guard) { g.states[0].Head = "h2" }, want: "somebody pushed"},
		"a push during the approval": {change: func(_ *autonomy.Unit, g *guard) {
			g.approver, g.states = "robot", []ports.RequestState{good, and(func(s *ports.RequestState) { s.Head = "h2" })}
		}, want: "somebody pushed", asked: true},
		"changes asked for during the approval": {change: func(_ *autonomy.Unit, g *guard) {
			g.approver, g.states = "robot", []ports.RequestState{good, and(func(s *ports.RequestState) { s.Against = []string{"carl"} })}
		}, want: "carl asked for changes", asked: true},
		"rules that need a person": {change: func(_ *autonomy.Unit, g *guard) { g.states[0].Barred = "the rules of the repo are not met" },
			want: "the rules of the repo are not met", asked: true},
		"an approval that meets the rules": {change: func(_ *autonomy.Unit, g *guard) {
			g.approver, g.states = "robot", []ports.RequestState{and(func(s *ports.RequestState) { s.Barred = "it needs an approval" }), good}
		}, asked: true},
		"a second account that fails": {change: func(_ *autonomy.Unit, g *guard) { g.refuses = errors.New("401") }, want: "error: the second account cannot approve: 401", asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			text, kind = c.text, c.text
			switch c.text {
			case "":
				text = "t1"
			case "-":
				text = ""
			}
			u, g := unit(), &guard{writers: []string{"ann", "bob"}, states: []ports.RequestState{good}}
			if c.change != nil {
				c.change(u, g)
			}
			reasons, against, err := question{env: env, forge: g}.ask(t.Context(), u)
			if err != nil {
				against = "error: " + err.Error()
			}
			if c.want == "" && (against != "" || len(reasons) != 4) || c.want != "" && (!strings.Contains(against, c.want) || reasons != nil) {
				t.Errorf("reasons %q, against %q, want %q", reasons, against, c.want)
			}
			if (len(g.approved) > 0) != c.asked || c.asked && g.approved[0] != "h1" {
				t.Errorf("the second account was asked for %q", g.approved)
			}
			if c.want == "" && g.approver != "" && !strings.Contains(reasons[3], "robot approved this commit") {
				t.Errorf("the record does not name the second account: %q", reasons)
			}
		})
	}
	if _, against, err := (question{env: env, forge: struct{ ports.Forge }{}}).ask(t.Context(), unit()); err != nil || !strings.Contains(against, "this forge cannot say") {
		t.Error("a forge that cannot tell:", against, err)
	}
}

// Without a person the log says so. A policy that sends plans to a person wins over the setting.
func TestAPlanIsApprovedWithoutAPerson(t *testing.T) {
	d := newDesk(t)
	ticket, plan := job("text", "one", "acme/app")
	ticket.Origin = &contract.Origin{Server: "s", People: []string{"ann"}, Text: contract.TextHash(ticket.Title, ticket.Body), Labeled: labeled}
	ask := func(class string, features map[string]any) ports.Decision {
		t.Helper()
		p := plan
		p.RiskClass = class
		c := &config.Config{Dir: d.dir, Features: map[string]config.Feature{"gates": {On: true, Settings: features}, "audit": {On: true}}}
		g, err := newGates(ports.Env{Config: c, Route: config.Route{Autonomy: "auto_now"}, Data: d.dir + "/route", Record: func(action, job string, detail any) error {
			_, err := d.log.Append("run", action, job, detail)
			return err
		}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.Approved(t.Context(), ticket, p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	origins := func() (n int) {
		t.Helper()
		recs, err := d.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.Action == "ticket.origin" {
				n++
			}
		}
		return n
	}
	if got := ask("code", nil); !got.NoPerson() || !strings.Contains(got.Reason, "approved automatically") {
		t.Errorf("%+v", got)
	}
	// A comment of the factory hides the proof on some trackers. The first one stays for the same text and label.
	proof := ticket.Origin
	ticket.Origin = &contract.Origin{Server: "s", People: []string{"ann"}, Text: proof.Text, Labeled: labeled, Why: "it was updated later"}
	ask("code", nil)
	ticket.Origin = proof
	ask("code", nil)
	recs, _ := d.log.Records()
	if last := originOf(recs, ticket.Key); last == nil || last.People[0] != "ann" || !last.Labeled.Equal(labeled) {
		t.Errorf("%+v", last)
	}
	// Somebody else sets the label again: the old proof is worth nothing, also when a comment hides the new one.
	for i, why := range []string{"", "it was updated later"} {
		ticket.Origin = &contract.Origin{Server: "s", People: []string{"ann", "eve"}, Text: proof.Text, Labeled: labeled.Add(time.Duration(i+1) * time.Hour), Why: why}
		ask("code", nil)
		recs, _ = d.log.Records()
		if last := originOf(recs, ticket.Key); !slices.Equal(last.People, ticket.Origin.People) || last.Why != why || !last.Labeled.Equal(ticket.Origin.Labeled) {
			t.Errorf("a newer label is not in the log: %+v", last)
		}
	}
	before := origins()
	ticket.Body, ticket.Origin = "other", nil
	ask("code", nil)
	recs, _ = d.log.Records()
	if last := originOf(recs, ticket.Key); origins() != before+1 || last.Why == "" || last.Text != contract.TextHash("t", "other") {
		t.Errorf("another text kept the old proof: %+v", last)
	}
	d.people("")
	if got := ask("code", map[string]any{"policy": "p.yaml"}); got.Allow || strings.Contains(got.Reason, "automatically") {
		t.Errorf("the setting won over the policy: %+v", got)
	}
}

func TestMergeAgain(t *testing.T) {
	dir := t.TempDir()
	r := config.Route{Autonomy: "auto_now"}
	r.To.Repos = []string{"acme/app"}
	c := &config.Config{Dir: dir, Routes: []config.Route{r}, Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}}
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	run := func(role string, args ...string) error {
		return command.All["merge-again"].Run(t.Context(), command.Env{Config: c, Data: dir, Actor: "x", Role: role}, args)
	}
	locked := func() bool {
		recs, err := log.Records()
		if err != nil {
			t.Fatal(err)
		}
		return autonomy.Replay(recs, false).Locked(c, r) != nil
	}
	if err := run("admin", "acme/app"); err == nil || !strings.Contains(err.Error(), "no merge has turned anything off") {
		t.Error("nothing was off:", err)
	}
	record := func(action, job string, detail any) error {
		_, err := log.Append("run", action, job, detail)
		return err
	}
	if err := autonomy.TurnOff(c, nil, record, "J-1", "main", r, "the main branch is broken"); err != nil || !locked() {
		t.Fatal("not off:", err)
	}
	for _, role := range []string{"viewer", "approver", "operator"} {
		if err := run(role, "acme/app"); err == nil || !strings.Contains(err.Error(), "refused: role "+role) || !locked() {
			t.Error(role, err)
		}
	}
	if err := run("admin"); err == nil || !locked() {
		t.Error("without a repo:", err)
	}
	if err := run("admin", "acme/other"); err == nil || !locked() {
		t.Error("another repo:", err)
	}
	if err := run("admin", "acme/app"); err != nil || locked() {
		t.Error("an admin:", err)
	}
	// One name on two servers: nobody may guess which one is meant.
	other := r
	r.To.Connection, other.To.Connection, other.To.Repos = "one", "two", []string{"acme/app", "acme/lib"}
	c.Connections = map[string]config.Connection{"one": {Type: "gitea", URL: "https://one.example.com"}, "two": {Type: "gitea", URL: "https://two.example.com"}}
	c.Routes = []config.Route{r, other}
	for _, r := range c.Routes {
		if err := autonomy.TurnOff(c, nil, record, "J-2", "main", r, "the main branch is broken"); err != nil {
			t.Fatal(err)
		}
	}
	if err := run("admin", "acme/app"); err == nil || !strings.Contains(err.Error(), "merge-again two:acme/app") || !locked() {
		t.Error("two servers:", err)
	}
	of := func(r config.Route, repo string) bool {
		recs, _ := log.Records()
		r.To.Repos = []string{repo}
		return autonomy.Replay(recs, false).Locked(c, r) != nil
	}
	if err := run("admin", "two:acme/app"); err != nil || !locked() || of(other, "acme/app") || !of(other, "acme/lib") {
		t.Error("only the repo that was named may be on again:", err)
	}
	if err := run("admin", "ACME/app"); err != nil || locked() {
		t.Error("the other server:", err)
	}
}

// A person takes back what another project had merged into the same repo.
func TestRevertedInASharedRepo(t *testing.T) {
	for level, want := range map[string]bool{"auto_now": true, "auto": false} {
		dir := t.TempDir()
		r, docs := config.Route{Autonomy: level}, config.Route{Autonomy: "auto"}
		r.To.Repos, docs.To.Repos = []string{"acme/app"}, []string{"acme/app"}
		c := &config.Config{Dir: dir, Routes: []config.Route{r, docs}, Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}}
		log, err := audit.Open(audit.File(dir))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append("run", "autonomy.opened", "J-1", autonomy.Opened{Key: autonomy.Key{Route: autonomy.RouteID(c, docs), Class: "docs"}, Level: "auto", Repo: "acme/app", ID: "1", Head: "h", Green: true}); err != nil {
			t.Fatal(err)
		}
		if err := command.All["reverted"].Run(t.Context(), command.Env{Config: c, Data: dir, Actor: "x", Role: "operator"}, []string{"J-1"}); err != nil {
			t.Fatal(err)
		}
		recs, _ := log.Records()
		if got := autonomy.Replay(recs, false).Locked(c, r) != nil; got != want {
			t.Errorf("%s: off %v", level, got)
		}
	}
}
