package afterwards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	_ "github.com/itumor/proofmill/factory/forge"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	_ "github.com/itumor/proofmill/factory/intake"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	_ "github.com/itumor/proofmill/internal/scm/github"
)

// scene is a finished job for ticket 7 of acme/app, with one open request for each repo.
type scene struct {
	t    *testing.T
	hub  *stub.GitHub
	env  command.Env
	log  *audit.Log
	urls []string
}

const jobName = "acme-app-7"

func newScene(t *testing.T, repos ...string) *scene {
	t.Helper()
	old := settle
	settle = 0
	t.Cleanup(func() { settle = old })
	x := &scene{t: t, hub: stub.NewGitHub(t)}
	t.Setenv("PROOFMILL_TEST_LOOK", x.hub.Token)
	x.hub.Issues["acme/app"] = []stub.Issue{{Number: 7, Title: "wrong sum", Body: "text", Author: "ann", Labels: []string{"bug", "proofmill-review"}, State: "open"}}
	r := config.Route{Autonomy: "propose"}
	r.From.Connection, r.From.Labels, r.To.Connection, r.To.Repos = "gh", []string{"factory"}, "gh", repos
	c := &config.Config{Dir: t.TempDir(), Routes: []config.Route{r}, Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}, "after_merge": {}}, // checks_test.go turns it on

		Connections: map[string]config.Connection{"gh": {Type: "github", URL: x.hub.URL, Path: "acme/app", Token: "env:" + "PROOFMILL_TEST_LOOK"}}}
	x.env = command.Env{Config: c, Data: t.TempDir(), Actor: "test", Role: "operator"}
	var err error
	if x.log, err = audit.Open(audit.File(x.env.Data)); err != nil {
		t.Fatal(err)
	}
	var changes []contract.Change
	for _, repo := range repos {
		changes = append(changes, contract.Change{Repo: repo, Files: []string{"a"}})
		x.urls = append(x.urls, x.request(repo, "work"))
	}
	x.add("gate.start", ports.Decision{Allow: true})
	x.add("plan", obj{"plan": contract.Plan{Scope: "s", RiskClass: "code", Changes: changes},
		"ticket": contract.Ticket{Key: jobName, Title: "wrong sum", Body: "text", Author: "ann", URL: x.hub.URL + "/acme/app/issues/7", Labels: []string{"factory", "bug"}}})
	x.add("job.opened", obj{"result": obj{"state": "opened", "requests": x.urls}})
	return x
}

func (x *scene) add(action string, detail any) {
	x.t.Helper()
	if _, err := x.log.Append("test", action, jobName, detail); err != nil {
		x.t.Fatal(err)
	}
}

// request opens a request and returns its address.
func (x *scene) request(repo, branch string) string {
	x.t.Helper()
	if len(x.hub.Pulls[repo]) == 0 {
		x.hub.Commit(repo, "main", map[string]string{"a": "1"})
	}
	x.hub.Commit(repo, branch, map[string]string{"a": branch})
	f, err := router.Forge(ports.Env{Config: x.env.Config, Route: x.env.Config.Routes[0]})
	if err != nil {
		x.t.Fatal(err)
	}
	r, err := f.Open(x.t.Context(), ports.OpenIn{Repo: repo, Base: "main", Branch: branch, Title: branch})
	if err != nil {
		x.t.Fatal(err)
	}
	return r.URL
}

func (x *scene) pull(url string) *stub.Pull {
	repo, _, _ := strings.Cut(strings.TrimPrefix(url, x.hub.URL+"/"), "/pull/")
	for _, p := range x.hub.Pulls[repo] {
		if fmt.Sprint(p.Number) == path.Base(url) {
			return p
		}
	}
	x.t.Fatal("no request ", url)
	return nil
}

func (x *scene) merge(url string)        { p := x.pull(url); p.Merged, p.State = true, "closed" }
func (x *scene) issue() *stub.Issue      { return &x.hub.Issues["acme/app"][0] }
func (x *scene) comments() int           { return len(x.hub.Comments["acme/app/7"]) }
func (x *scene) asked() map[string]Asked { return AskedOf(x.env.Data) }

func (x *scene) look(o Options) error { x.t.Helper(); return Look(x.t.Context(), x.env, o) }

func (x *scene) must() {
	x.t.Helper()
	if err := x.look(Options{}); err != nil {
		x.t.Fatal(err)
	}
}

// told lists the records of the look, without the prefix that all of them share.
func (x *scene) told() string {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		var f Followed
		json.Unmarshal(r.Detail, &f)
		if r.Action == "request.state" {
			out = append(out, f.State)
		} else if strings.HasPrefix(r.Action, "ticket.") || strings.HasPrefix(r.Action, "autonomy.") {
			out = append(out, r.Action)
		}
	}
	return strings.Join(out, " ")
}

func (x *scene) want(told, state string, comments int) {
	x.t.Helper()
	if got := x.told(); got != told || x.issue().State != state || x.comments() != comments {
		x.t.Errorf("recorded %q, the ticket is %s with %d comments; want %q, %s with %d", got, x.issue().State, x.comments(), told, state, comments)
	}
}

func TestAMergeClosesTheTicketOnce(t *testing.T) {
	x := newScene(t, "acme/app")
	x.must()
	x.must() // nothing new
	x.want("open", "open", 0)
	x.merge(x.urls[0])
	x.must()
	x.want("open merged ticket.closed", "closed", 1)
	if i := x.issue(); !slices.Equal(i.Labels, []string{"bug", "proofmill-done"}) {
		t.Error(i.Labels)
	}
	if c := x.hub.Comments["acme/app/7"][0]["body"].(string); !strings.Contains(c, x.urls[0]) || !strings.Contains(c, jobName) {
		t.Error(c)
	}
	calls := len(x.hub.Calls)
	x.must()
	x.want("open merged ticket.closed", "closed", 1)
	if len(x.hub.Calls) != calls {
		t.Error("a finished job was asked about again:", x.hub.Calls[calls:])
	}
	// A person opens it again. That is their decision.
	x.issue().State = "open"
	x.must()
	x.want("open merged ticket.closed", "open", 1)
}

func TestEveryRequestHasToBeMerged(t *testing.T) {
	x := newScene(t, "acme/app", "acme/web")
	x.merge(x.urls[0])
	x.must()
	x.must()
	x.want("merged open", "open", 0)
	x.merge(x.urls[1])
	x.must()
	x.want("merged open merged ticket.closed", "closed", 1)

	x = newScene(t, "acme/app", "acme/web")
	x.merge(x.urls[0])
	x.pull(x.urls[1]).State = "closed"
	x.must()
	x.must()
	x.want("merged closed", "open", 0)

	// The plan names a second repo, and the job ended with one request.
	x = newScene(t, "acme/app", "acme/web")
	x.add("job.opened", obj{"result": obj{"requests": x.urls[:1]}})
	x.merge(x.urls[0])
	x.must()
	x.want("merged", "open", 0)
}

func TestAClosedRequestIsAskedAgainOnlyByHand(t *testing.T) {
	x := newScene(t, "acme/app")
	x.pull(x.urls[0]).State = "closed"
	x.must()
	x.pull(x.urls[0]).State = "open"
	x.must()
	x.want("closed", "open", 0)
	if err := x.look(Options{Job: "another"}); err != nil {
		t.Fatal(err)
	}
	x.want("closed", "open", 0)
	if err := x.look(Options{Job: jobName}); err != nil {
		t.Fatal(err)
	}
	x.want("closed open", "open", 0)
}

func TestAMergedRevertOpensTheTicket(t *testing.T) {
	x := newScene(t, "acme/app")
	x.merge(x.urls[0])
	x.must()
	revert := x.request("acme/app", "revert")
	x.add("revert", obj{"reverts": []Reverted{{Repo: "acme/app", URL: revert}}})
	x.must()
	x.want("merged ticket.closed open", "closed", 1) // control: the revert is only open
	x.merge(revert)
	x.must()
	x.must()
	x.want("merged ticket.closed open merged ticket.opened", "open", 2)
	if i := x.issue(); !slices.Equal(i.Labels, []string{"bug", "proofmill-review"}) {
		t.Error("the factory must not begin again by itself:", i.Labels)
	}

	// Taken back before anybody looked: there is nothing to close.
	x = newScene(t, "acme/app")
	x.merge(x.urls[0])
	revert = x.request("acme/app", "revert")
	x.add("revert", obj{"reverts": []Reverted{{Repo: "acme/app", URL: revert}}})
	x.merge(revert)
	x.must()
	x.want("merged merged", "open", 0)
}

func TestCloseTicketIsASetting(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		set  *bool
		want string
	}{{nil, "merged ticket.closed"}, {&yes, "merged ticket.closed"}, {&no, "merged"}} {
		x := newScene(t, "acme/app")
		x.env.Config.Routes[0].CloseTicket = c.set
		x.merge(x.urls[0])
		x.must()
		if got := x.told(); got != c.want {
			t.Errorf("%v: %q, want %q", c.set, got, c.want)
		}
	}
}

// Two routes lead to one repo. The one whose label the ticket had says what happens.
func TestTheRouteOfTheTicketDecides(t *testing.T) {
	for _, first := range []bool{true, false} {
		x := newScene(t, "acme/app")
		no := false
		other := x.env.Config.Routes[0]
		other.From.Labels, other.CloseTicket = []string{"by-hand"}, &no
		if first {
			x.env.Config.Routes = append([]config.Route{other}, x.env.Config.Routes...)
		} else {
			x.env.Config.Routes = append(x.env.Config.Routes, other)
		}
		x.merge(x.urls[0])
		x.must()
		x.want("merged ticket.closed", "closed", 1)
	}
}

func TestATicketThatAPersonChangedIsKept(t *testing.T) {
	x := newScene(t, "acme/app")
	x.merge(x.urls[0])
	x.issue().Body = "something else"
	settle = time.Hour
	x.must()
	x.want("merged", "open", 0) // the orchestrator may still be at work
	settle = 0
	x.must()
	x.must()
	x.want("merged ticket.kept", "open", 0)
	x.issue().Body = "text"
	x.must()
	x.want("merged ticket.kept", "open", 0)
}

// A person wants more, so they give the merged ticket to the factory again. The job finds its old
// request and moves the ticket on, and that is no reason to close it.
func TestATicketThatWasPutBackAfterTheMerge(t *testing.T) {
	x := newScene(t, "acme/app")
	x.env.Config.Routes[0].CloseTicket = new(bool) // the merge is seen, and nothing is closed yet
	x.merge(x.urls[0])
	x.must()
	x.env.Config.Routes[0].CloseTicket = nil
	x.add("job.exists", obj{"result": obj{"state": "exists", "requests": x.urls}})
	x.must()
	x.must()
	x.want("merged ticket.kept", "open", 0)

	// Control: the second run opened another request, and that one is merged too.
	x = newScene(t, "acme/app")
	x.env.Config.Routes[0].CloseTicket = new(bool)
	x.merge(x.urls[0])
	x.must()
	x.env.Config.Routes[0].CloseTicket = nil
	next := x.request("acme/app", "more")
	x.add("job.opened", obj{"result": obj{"requests": []string{next}}})
	x.merge(next)
	x.must()
	x.want("merged merged ticket.closed", "closed", 1)
}

func TestATrackerThatRefuses(t *testing.T) {
	x := newScene(t, "acme/app")
	x.merge(x.urls[0])
	x.hub.Refused = map[string]int{"PATCH /repos/acme/app/issues/7": 403}
	for range 2 {
		if err := x.look(Options{}); err == nil {
			t.Error("the refusal was not told")
		}
	}
	x.want("merged ticket.failed", "open", 1)
	if a := x.asked()[jobName]; a.Problem == "" || a.At.IsZero() || strings.Contains(a.Problem, x.hub.Token) {
		t.Errorf("%+v", a)
	}
	x.hub.Refused = nil
	x.must()
	x.want("merged ticket.failed ticket.closed", "closed", 1)
	if a := x.asked()[jobName]; a.Problem != "" {
		t.Error("an old problem stays:", a)
	}
}

// The factory dies after the tracker did its part and before the record is written.
func TestACrashBeforeTheRecord(t *testing.T) {
	x := newScene(t, "acme/app")
	x.merge(x.urls[0])
	x.must()
	file := audit.File(x.env.Data)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cut := bytes.LastIndexByte(bytes.TrimSpace(b), '\n') + 1
	if !bytes.Contains(b[cut:], []byte("ticket.closed")) {
		t.Fatal("the last record is another one")
	}
	if err := os.WriteFile(file, b[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	if x.log, err = audit.Open(file); err != nil {
		t.Fatal(err)
	}
	x.want("merged", "closed", 1)
	x.must()
	x.want("merged ticket.closed", "closed", 1)
}

func TestTwoLooksAtOnce(t *testing.T) {
	x := newScene(t, "acme/app")
	x.merge(x.urls[0])
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			if err := x.look(Options{}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	x.want("merged ticket.closed", "closed", 1)

	free, err := alone(t.Context(), x.env.Data)
	if err != nil {
		t.Fatal(err)
	}
	defer free()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Look(ctx, x.env, Options{}); !errors.Is(err, ErrBusy) {
		t.Error(err)
	}
}

func (x *scene) questions() (n int) {
	for _, c := range x.hub.Calls {
		if c == "GET /repos/acme/app/pulls/"+path.Base(x.urls[0]) {
			n++
		}
	}
	return n
}

// The panel looks often. A young answer is good enough, and a forge without an answer keeps the last
// known state.
func TestTheAgeOfAnAnswer(t *testing.T) {
	x := newScene(t, "acme/app")
	before := x.questions()
	for range 3 {
		if err := x.look(Options{Age: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	if n := x.questions() - before; n != 1 {
		t.Error(n, "questions")
	}
	first := x.asked()[x.urls[0]]
	if first.At.IsZero() || first.Problem != "" {
		t.Fatalf("%+v", first)
	}
	x.hub.Refused = map[string]int{"GET /repos/acme/app/pulls/" + path.Base(x.urls[0]): 401}
	if err := x.look(Options{}); err == nil {
		t.Error("the refusal was not told")
	}
	if a := x.asked()[x.urls[0]]; a.Problem == "" || !a.At.Equal(first.At) {
		t.Errorf("%+v, before %+v", a, first)
	}
	x.want("open", "open", 0)
	x.hub.Refused = nil
	t.Setenv("PROOFMILL_TEST_LOOK", "")
	if err := x.look(Options{}); err == nil {
		t.Error("a missing token was not told")
	}
	if a := x.asked()[x.urls[0]]; !strings.Contains(a.Problem, "PROOFMILL_TEST_LOOK") || !a.At.Equal(first.At) {
		t.Errorf("%+v", a)
	}
	t.Setenv("PROOFMILL_TEST_LOOK", x.hub.Token)
	x.must()
	if a := x.asked()[x.urls[0]]; a.Problem != "" || !a.At.After(first.At) {
		t.Errorf("%+v", a)
	}
}

// The clock was a day ahead when the factory asked last. An answer from the future is no fresh one, or nobody
// would see a merge, and close its ticket, until that day has come.
func TestAnAnswerFromTheFutureIsNotFresh(t *testing.T) {
	x := newScene(t, "acme/app")
	x.must()
	known := x.asked()
	for name, a := range known {
		a.At = a.At.Add(24 * time.Hour)
		known[name] = a
	}
	if err := ledger.Replace(askedFile(x.env.Data), known); err != nil {
		t.Fatal(err)
	}
	x.merge(x.urls[0])
	x.must()
	x.want("open merged ticket.closed", "closed", 1)
}

func TestAJobOfAProjectThatIsGone(t *testing.T) {
	x := newScene(t, "acme/app")
	x.env.Config.Routes[0].To.Repos = []string{"acme/else"}
	x.merge(x.urls[0])
	x.must()
	x.want("", "open", 0)
	if a := x.asked()[x.urls[0]]; !strings.Contains(a.Problem, "no route") {
		t.Errorf("%+v", a)
	}
}

// The levels shadow and auto learn from a merge. It counts once, and one question serves both.
func TestAMergeCountsOnce(t *testing.T) {
	x := newScene(t, "acme/app")
	x.env.Config.Routes[0].Autonomy = "shadow"
	s := Session{Env: x.env, log: x.log}
	diff := []byte("diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-1\n+work\n")
	if _, err := autonomy.Open(s.Record, autonomy.RouteID(x.env.Config, x.env.Config.Routes[0]), "", "code", "shadow", nil, ports.Opened{Job: jobName, Repo: "acme/app", Class: "code", Level: "shadow",
		Request: ports.Request{ID: path.Base(x.urls[0]), URL: x.urls[0], Head: "h"}, Patch: diff}, diff, nil); err != nil {
		t.Fatal(err)
	}
	x.add("job.opened", obj{"result": obj{"state": "opened", "requests": x.urls}}) // the job ends after that
	x.merge(x.urls[0])
	before := x.questions()
	x.must()
	if n := x.questions() - before; n != 1 {
		t.Error(n, "questions")
	}
	x.must()
	x.must()
	if got := x.told(); strings.Count(got, "autonomy.outcome") != 1 || strings.Count(got, "merged") != 1 || strings.Count(got, "ticket.closed") != 1 {
		t.Error(got)
	}
}

// After its own merge the factory knows the new state, so an answer from before the merge does not count.
func TestItsOwnMergeCountsAtOnce(t *testing.T) {
	registered(t)
	x := newScene(t, "acme/app")
	earned(t, x, "acme/app")
	if err := x.look(Options{Age: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if state := x.issue().State; x.pull(x.urls[0]).Merged || state != "open" {
		t.Fatal("control: merged before the sweep, the ticket is", state)
	}
	if err := x.look(Options{Age: time.Hour, Merge: true}); err != nil {
		t.Fatal(err)
	}
	if told := x.told(); !x.pull(x.urls[0]).Merged || !strings.Contains(told, "open") || !strings.Contains(told, "merged") || x.issue().State != "closed" {
		t.Errorf("merged %v, recorded %q, the ticket is %s", x.pull(x.urls[0]).Merged, told, x.issue().State)
	}
}

// A job that stopped without a request asks for a person only as long as its ticket is open.
func TestTheTicketOfAStoppedJob(t *testing.T) {
	stop := func(x *scene) {
		x.add("gate.start", ports.Decision{Allow: true})
		x.add("job.refused", obj{"result": obj{"state": "refused", "reason": "refused: x"}})
	}
	begin := func(t *testing.T) *scene {
		x := newScene(t) // no repo, so no request
		x.hub.Commit("acme/app", "main", map[string]string{"a": "1"})
		stop(x)
		return x
	}
	x := begin(t)
	x.must()
	if x.want("", "open", 0); x.asked()[jobName].At.IsZero() {
		t.Error("nobody knows that the tracker was asked")
	}
	x.issue().State = "closed"
	x.must()
	x.must()
	x.want("ticket.gone", "closed", 0)
	stop(x) // somebody started it again
	x.must()
	x.want("ticket.gone ticket.gone", "closed", 0)

	x = begin(t)
	x.issue().State = "closed"
	x.add("gate.start", ports.Decision{Allow: true}) // it is at work
	x.must()
	x.want("", "closed", 0)

	x = begin(t)
	x.hub.Issues["acme/app"] = nil
	if err := x.look(Options{}); err == nil || x.asked()[jobName].Problem == "" || x.told() != "" {
		t.Errorf("a ticket that nobody finds: %v, %q", err, x.told())
	}
}

// slow is a forge that takes every question about the requests in never and does not answer in time.
type slow struct {
	ports.Forge
	asked *[]string
	never []string
}

func (s slow) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	*s.asked = append(*s.asked, id)
	if !slices.Contains(s.never, id) {
		return ports.RequestState{State: "merged", Head: strings.Repeat("a", 40)}, nil
	}
	if _, soon := ctx.Deadline(); len(*s.asked) > 1 && !soon {
		return ports.RequestState{}, errors.New("the second question may take minutes too")
	}
	return ports.RequestState{}, fmt.Errorf("GET: %w", os.ErrDeadlineExceeded)
}

// A question to a forge that hangs takes minutes, and a look has five. So a look asks such a forge once, and the
// requests on the others get their turn. A second question shows whether it is the forge or only one request.
func TestAForgeThatHangs(t *testing.T) {
	for name, never := range map[string][]string{"the forge": {"1", "2", "3"}, "one request": {"1"}, "another request": {"3"}} {
		t.Run(name, func(t *testing.T) { hangs(t, never) })
	}
}

func hangs(t *testing.T, never []string) {
	x := newScene(t, "acme/app")
	const web = "https://slow.example.com"
	c, asked := x.env.Config, []string(nil)
	c.Connections["slow"] = config.Connection{Type: "github", URL: web, Token: c.Connections["gh"].Token}
	var other []config.Route // two routes to the same forge
	for _, repo := range []string{"acme/one", "acme/two"} {
		r := config.Route{Autonomy: "propose"}
		r.From.Connection, r.To.Connection, r.To.Repos = "gh", "slow", []string{repo}
		r.From.Labels = []string{repo}
		other = append(other, r)
	}
	c.Routes = append(other, c.Routes...)
	provider := "hangs-test-" + strings.Join(never, "")
	ports.Register("request", provider, func(e ports.Env) (ports.Forge, error) {
		plain := *e.Config
		plain.Features = maps.Clone(e.Config.Features)
		delete(plain.Features, "request")
		e.Config = &plain
		f, err := router.Forge(e)
		if err == nil && e.Route.To.Connection == "slow" {
			f = slow{f, &asked, never}
		}
		return f, err
	})
	c.Features["request"] = config.Feature{On: true, Settings: map[string]any{"provider": provider}}
	var stuck []string
	for i, repo := range []string{"acme/one", "acme/one", "acme/two"} {
		job, url := fmt.Sprintf("slow-%d", i), fmt.Sprintf("%s/%s/pull/%d", web, repo, i+1)
		stuck = append(stuck, url)
		for action, detail := range map[string]any{
			"plan": obj{"plan": contract.Plan{Scope: "s", RiskClass: "code", Changes: []contract.Change{{Repo: repo, Files: []string{"a"}}}},
				"ticket": contract.Ticket{Key: job, Title: "t", Body: "b", Author: "ann", URL: x.hub.URL + "/acme/app/issues/9", Labels: []string{repo}}},
		} {
			if _, err := x.log.Append("test", action, job, detail); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := x.log.Append("test", "job.opened", job, obj{"result": obj{"state": "opened", "requests": []string{url}}}); err != nil {
			t.Fatal(err)
		}
	}
	x.merge(x.urls[0])
	questions := 3
	if len(never) == 3 {
		questions = 2
	}
	if err := x.look(Options{}); err == nil || len(asked) != questions {
		t.Errorf("the forge was asked %v, want %d questions: %v", asked, questions, err)
	}
	if told := x.told(); !strings.Contains(told, "merged") {
		t.Errorf("the merge on the other forge is not recorded: %q", told)
	}
	for _, url := range stuck {
		a, silent := x.asked()[url], slices.Contains(never, path.Base(url))
		if strings.Contains(a.Problem, "did not answer") != silent || a.At.IsZero() != silent {
			t.Errorf("%s: %+v", url, a)
		}
	}
	asked = nil
	if _ = x.look(Options{}); len(asked) != min(len(never), 2) {
		t.Errorf("the next look asked %v", asked)
	}
}
