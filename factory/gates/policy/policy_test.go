package policy

import (
	"encoding/json"
	"github.com/itumor/proofmill/factory/contract"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func TestAuthorizeWithPeople(t *testing.T) {
	f, err := parse([]byte("version: 1\npeople:\n  - { id: a@x, role: approver, also: [Alice] }\n  - { id: b@x, role: approver }\n  - { id: c@x, also: [carl] }\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		actor, requester string
		want             bool
	}{
		{"b@x", "alice", true}, {"b@x", "carl", true}, {"a@x", "a@x", false}, {"a@x", " ALICE ", false},
		{"a@x", "Alice", false}, {"b@x", "nobody", false}, {"b@x", "", false}, {"z@x", "carl", false},
	} {
		if d := f.Authorize(ports.AuthRequest{Actor: c.actor, Role: "approver", Action: "approve", Requester: c.requester}); d.Allow != c.want || d.Policy != f.ID {
			t.Errorf("%+v: %+v", c, d)
		}
	}
}

func TestBadFiles(t *testing.T) {
	for name, text := range map[string]string{
		"no version":     "people: []",
		"unknown key":    "version: 1\nplan_aproval: [all]",
		"unknown role":   "version: 1\npeople: [{ id: a, role: root }]",
		"shared name":    "version: 1\npeople: [{ id: a, role: viewer, also: [x] }, { id: b, role: admin, also: [X] }]",
		"empty name":     "version: 1\npeople: [{ id: ' ', role: viewer }]",
		"plain issuer":   "version: 1\nlogin: { issuer: 'http://login.example.com', client_id: x }",
		"unsafe claim":   "version: 1\nlogin: { claim: preferred_username }",
		"two documents":  "version: 1\n---\nversion: 2",
		"missing client": "version: 1\nlogin: { issuer: 'https://login.example.com' }",
	} {
		if _, err := parse([]byte(text)); err == nil {
			t.Error(name)
		}
	}
	if _, err := parse([]byte("version: 1\nlogin: { issuer: 'https://login.example.com', client_id: x }\nplan_approval: [all]")); err != nil {
		t.Error("control:", err)
	}
}

func TestAnExternalProviderBringsItsOwnSettings(t *testing.T) {
	for want, provider := range map[bool]any{true: []any{"builtin", "exec:./rule"}, false: "builtin"} {
		_, err := Load(&config.Config{Dir: t.TempDir(), Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"provider": provider, "call_timeout_s": 5.0}}}})
		if (err == nil) != want {
			t.Errorf("%v: %v", provider, err)
		}
	}
}

func TestMisspeltSetting(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("version: 7"), 0o600)
	load := func(key string) (*File, error) {
		return Load(&config.Config{Dir: dir, Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{key: "p.yaml"}}}})
	}
	if _, err := load("polcy"); err == nil {
		t.Error("a misspelt policy means no policy")
	}
	if f, err := load("policy"); err != nil || f.Version != 7 {
		t.Error("control:", f, err)
	}
}

func TestRemovedPolicy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.yaml")
	write := func(version string) {
		if err := os.WriteFile(path, []byte("version: "+version+"\npeople:\n  - { id: a@x, role: approver }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log, _ := audit.Open(audit.File(dir))
	record := func(action, job string, d any) error { _, err := log.Append("me", action, job, d); return err }
	on := &config.Config{Dir: dir, Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"policy": "p.yaml"}}}}
	off := &config.Config{Dir: dir, Features: map[string]config.Feature{"gates": {On: true}}}
	for i, c := range []struct {
		c       *config.Config
		version string
		ok      bool
	}{{off, "3", true}, {on, "3", true}, {on, "3", true}, {off, "3", false}, {on, "2", false}, {on, "4", true}, {on, "3", false}} {
		write(c.version)
		if _, err := Current(c.c, audit.File(dir), record); (err == nil) != c.ok {
			t.Errorf("step %d: %v", i, err)
		}
	}
}

func TestFirstAnswerIsFinal(t *testing.T) {
	log, _ := audit.Open(audit.File(t.TempDir()))
	w := Wanted{Job: "J", Requester: "a"}
	early, _ := json.Marshal(Answered{w.Hash(), true, "x"})
	log.Append("x", "approval.answer", "J", json.RawMessage(early)) // before the question
	log.Append("p", "approval.wanted", "J", w.Detail())
	log.Append("b", "approval.answer", "J", Answered{w.Hash(), false, "b"})
	log.Append("c", "approval.answer", "J", Answered{w.Hash(), true, "c"})
	recs, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	if asked, a := Answer(recs, w.Hash()); !asked || a == nil || a.Approve || a.By != "b" {
		t.Errorf("%t %+v", asked, a)
	}
}

func TestLoginOf(t *testing.T) {
	f, err := parse([]byte("version: 1\npeople:\n  - { id: kim@x, role: approver }\n  - { id: jos\u00e9@x, role: viewer }\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		claim, id string
		want      bool
	}{{"email", "kim@x", true}, {"email", "KIM@x", true}, {"sub", "KIM@x", false}, {"sub", "kim@x", true},
		{"email", "\u212aim@x", false}, {"email", "jos\u00e9@x", true}, {"email", "JOS\u00c9@x", false}} {
		f.Login.Claim = c.claim
		if _, ok := f.LoginOf(c.id); ok != c.want {
			t.Errorf("%+v: %t", c, ok)
		}
	}
}

// Whoever wrote a part of the ticket has asked for it.
func TestEditorsCannotApprove(t *testing.T) {
	f := &File{People: []Person{{ID: "ann@x", Role: "operator", Also: []string{"ann"}}, {ID: "bob@x", Role: "approver", Also: []string{"bob"}}, {ID: "cy@x", Role: "approver"}}}
	want := func(body string, editors ...string) Wanted {
		return Want(contract.Ticket{Key: "T-1", Title: "t", Body: body, Author: "ann", Editors: editors}, contract.Plan{RiskClass: "code"})
	}
	for _, c := range []struct {
		editors []string
		actor   string
		allow   bool
	}{{nil, "bob@x", true}, {[]string{"bob"}, "bob@x", false}, {[]string{"ann", "bob"}, "cy@x", true}, {[]string{"a stranger"}, "cy@x", false}} {
		if d := f.MayApprove(want("x", c.editors...), c.actor, "approver"); d.Allow != c.allow {
			t.Errorf("%v %s: %+v", c.editors, c.actor, d)
		}
	}
	long := strings.Repeat("x", shown)
	if want("a").Hash() == want("b").Hash() || want(long+"a").Hash() == want(long+"b").Hash() {
		t.Error("an approval survives a change of the text")
	}
}

// Somebody edited the ticket while it waited. The page must not offer the plan of the old text,
// because an approval of it does nothing.
func TestOnlyTheNewestPlanOfATicketIsOpen(t *testing.T) {
	want := func(url, text, repo, scope string) Wanted {
		return Want(contract.Ticket{Key: "o-r-1", URL: url, Title: "t", Body: text}, contract.Plan{Scope: scope, Changes: []contract.Change{{Repo: repo}}})
	}
	asked := func(list ...Wanted) (recs []audit.Record) {
		for _, w := range list {
			b, _ := json.Marshal(w.Detail())
			recs = append(recs, audit.Record{Action: "approval.wanted", Job: w.Job, Detail: b})
		}
		return recs
	}
	old, edited := want("u", "a", "o/r", "1"), want("u", "b", "o/r", "2")
	if got := Open(asked(old, edited)); len(got) != 1 || got[0].Plan.Scope != "2" {
		t.Errorf("%+v", got)
	}
	if got := Open(asked(old, edited, old)); len(got) != 1 || got[0].Plan.Scope != "1" {
		t.Errorf("the edit was taken back: %+v", got)
	}
	// Control: another ticket, or a second route that leads to another repo, waits for itself.
	if got := Open(asked(old, want("u", "a", "o/web", "2"), want("other", "a", "o/r", "3"))); len(got) != 3 {
		t.Errorf("%+v", got)
	}
}
