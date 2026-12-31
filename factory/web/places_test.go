package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/control"
)

func TestWhoHasThePlaces(t *testing.T) {
	p := newPanel(t)
	c, _, page := p.login("vera@example.com", nil, nil)
	const title = "Waiting for a place:"
	if strings.Contains(page, title) {
		t.Error("no factory works, and a ticket waits for a place")
	}
	k, err := control.Keep(p.dir, "ada")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k.Close() })
	say := func(places *control.Places) string {
		t.Helper()
		if err := k.Say(func(w *control.Watch) { w.Working, w.Places = true, places }); err != nil {
			t.Fatal(err)
		}
		_, page := p.get(c, "/")
		return page
	}
	taken := []control.Taken{{Project: "Shop", Jobs: 3}, {Project: "<b>Site", Jobs: 1}}
	if page := say(&control.Places{Taken: taken}); strings.Contains(page, title) || !strings.Contains(page, "It works now.") {
		t.Error("nobody waits:", page)
	}
	page = say(&control.Places{Taken: taken, Waits: []control.Queued{{Ticket: "31", Project: "<b>Site"},
		{Ticket: "12", Project: "Shop", Why: "the project has all of its 3 (routes[].parallel)"}}})
	for _, want := range []string{"<b>" + title + "</b> Shop has 3, &lt;b&gt;Site has 1.", "<li>31 of &lt;b&gt;Site waits for a place</li>",
		"<li>12 of Shop waits for a place: the project has all of its 3 (routes[].parallel)</li>"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
	if page := say(nil); strings.Contains(page, title) {
		t.Error("the list stays after the round:", page)
	}
}
