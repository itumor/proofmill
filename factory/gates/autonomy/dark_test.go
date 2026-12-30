package autonomy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// conditions puts a stand-in in the place of the check whether a project is ready.
func conditions(t *testing.T, open *[]string) {
	t.Helper()
	old := OpenConditions
	OpenConditions = func(*config.Config, int, []audit.Record, time.Time) []string { return *open }
	t.Cleanup(func() { OpenConditions = old })
}

// night is a project that asks for the dark. Each read of its settings is one after a restart.
type night struct {
	*world
	file config.Config
}

func newNight(t *testing.T) *night {
	w := atOnce(t)
	w.route.Name, w.route.Mode, w.route.Autonomy = "Shop", "dark", nil
	n := &night{world: w}
	n.file = config.Config{Routes: []config.Route{w.route}, Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}}
	return n
}

func (n *night) record(action, job string, detail any) error {
	_, err := n.log.Append("test", action, job, detail)
	return err
}

func (n *night) load() *config.Config {
	n.t.Helper()
	c := n.file
	c.Routes = slices.Clone(c.Routes)
	recs, err := n.log.Records()
	if err != nil {
		n.t.Fatal(err)
	}
	Darken(&c, recs, time.Now())
	return &c
}

func (n *night) dark() bool { n.t.Helper(); return n.load().Routes[0].Dark }

func (n *night) admin() []string {
	n.t.Helper()
	recs, _ := n.log.Records()
	open, err := GoDark(n.load(), 0, recs, n.record, time.Now())
	if err != nil {
		n.t.Fatal(err)
	}
	return open
}

func (n *night) look() []string {
	n.t.Helper()
	recs, _ := n.log.Records()
	did, err := Fall(n.load(), recs, n.record, time.Now())
	if err != nil {
		n.t.Fatal(err)
	}
	return did
}

func TestDarkNeedsAnAdminAndEveryCondition(t *testing.T) {
	open := []string{"Only 7 of 20 tickets are merged."}
	conditions(t, &open)
	n := newNight(t)
	if n.dark() {
		t.Error("the word in the file is enough")
	}
	if got := n.admin(); !slices.Equal(got, open) || n.dark() {
		t.Error("an admin turned it on with an open condition:", got)
	}
	open = nil
	if n.dark() {
		t.Error("it turned itself on when the last condition was met")
	}
	if why, _ := WhyLight(n.load(), 0, nil, time.Now()); why != "no admin has turned it on yet" {
		t.Error(why)
	}
	if got := n.admin(); got != nil || !n.dark() {
		t.Error("every condition is met and an admin asked:", got)
	}
}

func TestANumberBelowItsTargetEndsTheDark(t *testing.T) {
	const low = "Still good after 7 days: 17 of 20, the target is 19 of 20."
	var open []string
	conditions(t, &open)
	n := newNight(t)
	n.admin()
	if did := n.look(); did != nil || !n.dark() {
		t.Fatal("control: it is dark while the numbers are good:", did)
	}
	open = []string{low}
	if n.dark() {
		t.Error("the settings of the next merge still say dark, before anybody wrote it down")
	}
	if did := n.look(); len(did) != 1 || !strings.Contains(did[0], "Shop") || !strings.Contains(did[0], low) {
		t.Error("nobody is told which number it was:", did)
	}
	recs, _ := n.log.Records()
	last := recs[len(recs)-1]
	var d Darkness
	if json.Unmarshal(last.Detail, &d); last.Action != "dark.off" || !slices.Equal(d.Open, open) || !strings.Contains(d.Why, low) {
		t.Error(last.Action, string(last.Detail))
	}
	if did := n.look(); did != nil {
		t.Error("it is told twice:", did)
	}
	open = nil // the numbers are good again, and the program started anew
	if n.look(); n.dark() {
		t.Error("it turned itself on again")
	}
	if n.admin(); !n.dark() {
		t.Error("an admin cannot turn it on again")
	}
}

// Whoever takes the word out and puts it back must not get the old permission back with it.
func TestTheDarkEndsWithItsSetting(t *testing.T) {
	var open []string
	conditions(t, &open)
	n := newNight(t)
	n.admin()
	n.file.Routes[0].Mode = ""
	if did := n.look(); len(did) != 1 {
		t.Error(did)
	}
	n.file.Routes[0].Mode = "dark"
	if n.dark() {
		t.Error("the word came back, and with it the dark")
	}
	n.admin()
	n.file.Routes[0].To.Repos = []string{"team/other"}
	if n.dark() {
		t.Error("another repo has the permission of the first one")
	}
}

func TestAVersionWithoutTheCheckRunsNothingDark(t *testing.T) {
	n := newNight(t)
	if n.admin() == nil || n.dark() {
		t.Error("nobody looked at the conditions, and it runs without people")
	}
}

func TestWhatADarkProjectMerges(t *testing.T) {
	var open []string
	conditions(t, &open)
	n := newNight(t)
	n.admin()
	n.conf = n.load()
	n.route = n.conf.Routes[0]
	if id := n.ready(safe); !n.merges(id) {
		t.Fatal("control: an ordinary change waits:", n.held())
	}
	if id := n.open("identity_access", good, safe); n.merges(id) {
		t.Error("a protected class merged in the dark")
	}
	id := n.ready(safe) // open when the dark ends
	open = []string{"A number is below its target."}
	n.look()
	n.conf = n.load()
	n.route = n.conf.Routes[0]
	if n.merges(id) {
		t.Error("it merged after the dark had ended")
	}

	open = nil
	n.admin()
	n.conf = n.load()
	n.route = n.conf.Routes[0]
	recs, _ := n.log.Records()
	state := Replay(recs, false)
	if n.merges(id) || !state.Early(n.load(), state.Units[len(state.Units)-1]) {
		t.Error("a request from before merged when an admin turned the dark on again")
	}
	n.must("autonomy.main", "J-1", event{Route: RouteID(n.conf, n.world.route), Repo: "team/app", ID: "1", CI: "passed"})
	if id := n.ready(safe); !n.merges(id) {
		t.Error("the next one waits:", n.held())
	}
}

// A connection keeps its name when somebody gives it another address, and then it is another server.
func TestAnotherServerAsksAnAdminAgain(t *testing.T) {
	var open []string
	conditions(t, &open)
	n := newNight(t)
	at := func(server string) {
		n.file.Connections = map[string]config.Connection{"forge": {Type: "gitea", URL: "https://" + server}}
	}
	at("one.example.com")
	if n.admin(); !n.dark() {
		t.Fatal("control: it is dark")
	}
	at("two.example.com")
	if why, _ := WhyLight(n.load(), 0, func() []audit.Record { r, _ := n.log.Records(); return r }(), time.Now()); n.dark() || why != elsewhere {
		t.Error("the permission went along to another server:", why)
	}
	if did := n.look(); len(did) != 1 {
		t.Error(did)
	}
	if at("one.example.com"); n.dark() {
		t.Error("it came back with the old address")
	}
}

func TestNoDarkWhereAutoModeIsForbidden(t *testing.T) {
	var open []string
	conditions(t, &open)
	n := newNight(t)
	n.file.AllowAutoMode = new(bool)
	if _, err := GoDark(n.load(), 0, nil, n.record, time.Now()); err == nil {
		t.Error("the log says that a project is dark that may not be")
	}
}
