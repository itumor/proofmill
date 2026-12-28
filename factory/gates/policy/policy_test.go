package policy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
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
