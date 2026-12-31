package order

import (
	"bytes"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/control"
)

func TestWhoHasThePlaces(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("test", "gate.start", key(1), map[string]bool{"allow": true}); err != nil {
		t.Fatal(err)
	}
	show := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := run(&out, command.Env{Config: settings(4), Data: data}, nil, (&story{}).now()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const title = "Waits for a place now"
	if text := show(); strings.Contains(text, title) {
		t.Error("no factory works, and a ticket waits for a place:", text)
	}
	k, err := control.Keep(data, "ada")
	if err != nil {
		t.Fatal(err)
	}
	p := &control.Places{Taken: []control.Taken{{Project: "Shop", Jobs: 3}, {Project: "Web\nsite", Jobs: 1}}}
	say := func(p *control.Places) {
		t.Helper()
		if err := k.Say(func(w *control.Watch) { w.Places = p }); err != nil {
			t.Fatal(err)
		}
	}
	if say(p); strings.Contains(show(), title) {
		t.Error("nobody waits, and the list is there:", show())
	}
	p.Waits = []control.Queued{{Ticket: "12", Project: "Shop", Why: "the project has all of its 3 (routes[].parallel)"}, {Ticket: "31", Project: "Web\nsite"}}
	say(p)
	text := show()
	for _, want := range []string{title + " (Shop has 3, Web\ufffdsite has 1):\n",
		"  12 of Shop waits for a place: the project has all of its 3 (routes[].parallel)\n", "  31 of Web\ufffdsite waits for a place\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if text := show(); strings.Contains(text, title) {
		t.Error("the factory ended, and a ticket still waits for a place:", text)
	}
}
