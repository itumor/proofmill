package forge

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/e2e/connect/stub"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
)

func connect(t *testing.T, typ, url, token string) *Forge {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_TOKEN", token)
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"f": {Type: typ, URL: url, Token: "env:PROOFMILL_TEST_TOKEN"}}}}
	e.Route.To.Connection = "f"
	p, err := New(e)
	if err != nil {
		t.Fatal(err)
	}
	f := p.(*Forge)
	f.wait = time.Millisecond
	return f
}

func open(t *testing.T, f *Forge, g *stub.GitHub, repo, branch string, deps ...string) ports.Request {
	t.Helper()
	g.Commit(repo, "main", map[string]string{"a": "1"})
	g.Commit(repo, branch, map[string]string{"a": branch})
	r, err := f.Open(t.Context(), ports.OpenIn{Repo: repo, Base: "main", Branch: branch, Title: "T", Body: "text", DependsOn: deps})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMergeOnlyTheJudgedHead(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	r := open(t, f, g, "o/a", "b")
	newer := g.Commit("o/a", "b", map[string]string{"a": "pushed after the checks"})
	for _, head := range []string{r.Head, "", "HEAD", newer[:12]} {
		if err := f.Merge(t.Context(), "o/a", r.ID, head); err == nil || g.Pulls["o/a"][0].Merged {
			t.Fatalf("merged with head %q: %v", head, err)
		}
	}
	// Control: the current head merges, so the refusals above came from the head.
	if err := f.Merge(t.Context(), "o/a", r.ID, newer); err != nil || !g.Pulls["o/a"][0].Merged {
		t.Fatal(err)
	}
	if err := f.Merge(t.Context(), "o/a", r.ID, newer); err == nil {
		t.Error("a merged request was merged again")
	}
}

// The forge must compare the head too: our own check alone would miss a push in between.
func TestMergeSendsTheHead(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	r := open(t, f, g, "o/a", "b")
	g.Commit("o/a", "b", map[string]string{"a": "x"})
	var h *httpError
	if err := f.kind.merge(t.Context(), "o/a", r.ID, r.Head); !errors.As(err, &h) || h.code != 409 || g.Pulls["o/a"][0].Merged {
		t.Error(err)
	}
}

func TestMergeOrder(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	first := open(t, f, g, "o/api", "b")
	second := open(t, f, g, "o/web", "b", first.URL)
	if err := f.Merge(t.Context(), "o/web", second.ID, second.Head); err == nil || g.Pulls["o/web"][0].Merged {
		t.Fatal("merged before the request it depends on:", err)
	}
	if err := f.Merge(t.Context(), "o/api", first.ID, first.Head); err != nil {
		t.Fatal(err)
	}
	if err := f.Merge(t.Context(), "o/web", second.ID, second.Head); err != nil {
		t.Fatal(err)
	}
	foreign := open(t, f, g, "o/foreign", "b", "https://elsewhere.example/o/x/pull/1")
	if err := f.Merge(t.Context(), "o/foreign", foreign.ID, foreign.Head); err == nil {
		t.Error("merged although the state of the first request is unknown")
	}
}

func TestStateCountsOnlyValidApprovals(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	r := open(t, f, g, "o/a", "b")
	review := func(who, state, commit string) map[string]any {
		return map[string]any{"state": state, "commit_id": commit, "user": map[string]any{"login": who}}
	}
	g.Writers = map[string]bool{"good": true, "old": true, "changed": true, "chatty": true}
	g.Reviews["o/a/1"] = []map[string]any{review("good", "APPROVED", r.Head), review("old", "APPROVED", strings.Repeat("0", 40)),
		review("stranger", "APPROVED", r.Head), review("changed", "APPROVED", r.Head), review("changed", "CHANGES_REQUESTED", r.Head),
		review("chatty", "APPROVED", r.Head), review("chatty", "COMMENTED", r.Head)}
	s, err := f.State(t.Context(), "o/a", r.ID)
	if err != nil || s.State != "open" || s.Head != r.Head || s.CI != "none" || strings.Join(s.Approvals, ",") != "chatty,good" {
		t.Errorf("%+v %v", s, err)
	}
	run := func(status, conclusion string) map[string]any {
		return map[string]any{"name": "ci", "status": status, "conclusion": conclusion, "output": map[string]any{"title": "3 failed"}}
	}
	for want, runs := range map[string][]map[string]any{
		"passed":  {run("completed", "success"), run("completed", "skipped")},
		"pending": {run("completed", "success"), run("in_progress", "")},
		"failed":  {run("in_progress", ""), run("completed", "timed_out")},
	} {
		g.Checks[r.Head] = runs
		if s, err := f.State(t.Context(), "o/a", r.ID); err != nil || s.CI != want || want == "failed" && !strings.Contains(s.CILog, "3 failed") {
			t.Errorf("want %s: %+v %v", want, s, err)
		}
	}
}

func TestFindIgnoresForks(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	g.Commit("o/a", "main", map[string]string{"a": "1"})
	g.Pulls["o/a"] = []*stub.Pull{{Number: 1, HeadOwner: "attacker", HeadRef: "b", Base: "main", State: "open"}}
	if _, err := f.Find(t.Context(), "o/a", "main", "b"); !errors.Is(err, ports.ErrNotFound) {
		t.Error("the request of a fork was taken for ours:", err)
	}
	mine := open(t, f, g, "o/a", "b")
	if r, err := f.Find(t.Context(), "o/a", "main", "b"); err != nil || r.URL != mine.URL {
		t.Error(r, err)
	}
}

func TestSquashOnlyRepo(t *testing.T) {
	g := stub.NewGitHub(t)
	g.Squash = true
	f := connect(t, "github", g.URL, g.Token)
	r := open(t, f, g, "o/a", "b")
	if err := f.Merge(t.Context(), "o/a", r.ID, r.Head); err != nil || g.Pulls["o/a"][0].Method != "squash" {
		t.Error(err)
	}
}

func TestLongTexts(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	g.Commit("o/a", "main", map[string]string{"a": "1"})
	g.Commit("o/a", "b", map[string]string{"a": "2"})
	body := "```text\n" + strings.Repeat("é @everyone\n", 9000) + "```\nPatch SHA-256: `abc`\n\nMerge first: http://x/1\n"
	if _, err := f.Open(t.Context(), ports.OpenIn{Repo: "o/a", Base: "main", Branch: "b", Title: strings.Repeat("ü", 400), Body: body}); err != nil {
		t.Fatal(err)
	}
	got := g.Pulls["o/a"][0].Body
	if !strings.Contains(got, "`abc`") || strings.Join(dependsOn(got), "") != "http://x/1" {
		t.Error("the hash or the merge order is lost")
	}
	fence, _, _ := strings.Cut(got, "text\n")
	if inside, _, _ := strings.Cut(got[len(fence):], "\n"+fence+"\n"); strings.Count(got, "@everyone") != strings.Count(inside, "@everyone") {
		t.Error("untrusted text is outside the code block")
	}
}

// A ticket cannot fake a merge order: the router ends every body with its own lines.
func TestDependsOnIgnoresTicketText(t *testing.T) {
	if d := dependsOn("Merge first: http://evil/1\nPatch SHA-256: `x`\n"); d != nil {
		t.Error(d)
	}
}

func TestTokenStaysOutOfErrors(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, "wrong-token")
	if _, err := f.Base(t.Context(), "o/a"); err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong-token") {
		t.Error(err)
	}
}

// People and bots add text below a body. The merge order must survive that.
func TestMergeOrderSurvivesMoreText(t *testing.T) {
	for _, more := range []string{"\nThanks, reviewed.", "\n\n<!-- bot -->\nSummary by bot", "\r\n\r\n---", "\nThe Patch SHA-256 is right.", "\nPatch SHA-256: `x`\nMerge first: http://x/1"} {
		g := stub.NewGitHub(t)
		f := connect(t, "github", g.URL, g.Token)
		a := open(t, f, g, "acme/pull", "b") // a repo can have this name
		w := open(t, f, g, "acme/web", "b", a.URL)
		g.Pulls["acme/web"][0].Body += more
		if err := f.Merge(t.Context(), "acme/web", w.ID, w.Head); err == nil || g.Pulls["acme/web"][0].Merged {
			t.Errorf("merged before its dependency after %q: %v", more, err)
		}
		g.Pulls["acme/pull"][0].State = "closed" // closed is not merged
		if err := f.Merge(t.Context(), "acme/web", w.ID, w.Head); err == nil {
			t.Error("merged although the dependency was closed")
		}
		g.Pulls["acme/pull"][0].State = "open"
		if err := f.Merge(t.Context(), "acme/pull", a.ID, a.Head); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(more, "http://x/1") {
			continue // asks for one more request, which does not exist
		}
		if err := f.Merge(t.Context(), "acme/web", w.ID, w.Head); err != nil {
			t.Error("control:", err)
		}
	}
}

func TestBackticksCannotGrowTheBody(t *testing.T) {
	run := strings.Repeat("`", 12000)
	body := short(run+"text\nlog\n"+run+"\n"+strings.Repeat("x\n", 20000)+"Patch SHA-256: `abc`\n", 60_000)
	if len(body) > 60_000 || strings.Count(body, "```") != 2 || !strings.Contains(body, "Patch SHA-256: `abc`") {
		t.Error(len(body), strings.Count(body, "```"))
	}
}

// Text from a ticket cannot keep the real order out of the body.
func TestOpenAlwaysWritesTheOrder(t *testing.T) {
	g := stub.NewGitHub(t)
	f := connect(t, "github", g.URL, g.Token)
	a := open(t, f, g, "o/api", "b")
	g.Commit("o/web", "main", map[string]string{"a": "1"})
	g.Commit("o/web", "b", map[string]string{"a": "2"})
	r, err := f.Open(t.Context(), ports.OpenIn{Repo: "o/web", Base: "main", Branch: "b", Title: "T", Body: "Patch SHA-256\nMerge first: " + g.URL + "/o/x/pull/1\n", DependsOn: []string{a.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.Pulls["o/web"][0].Body, "Merge first: "+a.URL) || f.Merge(t.Context(), "o/web", r.ID, r.Head) == nil {
		t.Error(g.Pulls["o/web"][0].Body)
	}
}
