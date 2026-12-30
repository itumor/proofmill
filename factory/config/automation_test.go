package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAutoMode(t *testing.T) {
	guarded := []string{"identity"}
	for _, c := range []struct {
		r         Route
		class     string
		level     string
		conflicts bool
	}{
		{Route{}, "code", "propose", false},
		{Route{ResolveConflicts: true}, "code", "propose", true},
		{Route{Autonomy: "auto_now"}, "code", "auto_now", false},
		{Route{AutoMode: true}, "code", "auto_now", true},
		{Route{AutoMode: true, Autonomy: "propose"}, "code", "auto_now", true},
		{Route{AutoMode: true}, "identity", "propose", true},
	} {
		if l := c.r.Level(c.class, guarded); l != c.level || c.r.Conflicts() != c.conflicts {
			t.Errorf("%+v for %s: %s, %v", c.r, c.class, l, c.r.Conflicts())
		}
	}
}

const automated = `version: 1
connections:
  tickets: { type: jira, flavor: cloud, url: "https://jira.example.com", token: "env:PROOFMILL_A", path: SHOP }
  forge: { type: gitea, url: "https://git.example.com", token: "env:PROOFMILL_B" }
routes:
  - from: { connection: tickets, labels: [factory] } # the shop
    to: { connection: forge, repos: [shop/checkout] }
    recover: 2 # it was flaky
    autonomy: auto
    close_ticket: false
  - from: { connection: tickets, labels: [docs] }
    to: { connection: forge, repos: [shop/docs] }
`

func can(t *testing.T, names ...string) {
	old := Can
	Can = map[string]bool{}
	trackers, forges := Trackers, Forges
	Trackers, Forges = []string{"jira"}, []string{"gitea"}
	for _, n := range names {
		Can[n] = true
	}
	t.Cleanup(func() { Can, Trackers, Forges = old, trackers, forges })
}

func placed(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// flip sets the switches of a project as the panel does.
func flip(t *testing.T, file string, i int, a Automation, changes ...string) (*Config, error) {
	t.Helper()
	rev, err := Revision(file, changes...)
	if err != nil {
		t.Fatal(err)
	}
	d, err := EditAutomation(file, rev, i, a, changes...)
	if err != nil {
		return nil, err
	}
	if err := d.Write(filepath.Join(t.TempDir(), "backup.yaml")); err != nil {
		t.Fatal(err)
	}
	c, err := Load(file, changes...)
	if err != nil {
		t.Fatal(err)
	}
	return c, nil
}

func TestAutoModeOffGivesBackTheSwitches(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	for _, kept := range []string{"in the file", "in the changes file"} {
		file := placed(t, automated)
		var changes []string
		if kept != "in the file" { // a file that exists already is used, also where factory.yaml can be written
			changes = []string{filepath.Join(t.TempDir(), "changes.yaml")}
			os.WriteFile(changes[0], []byte("limits: { parallel: 2 }\n"), 0o600)
		}
		before, err := Load(file, changes...)
		if err != nil {
			t.Fatal(err)
		}
		was := before.Routes[0].Automation()
		on := was
		on.Auto = true
		c, err := flip(t, file, 0, on, changes...)
		if err != nil {
			t.Fatal(kept, err)
		}
		r := c.Routes[0]
		if r.Level("code", c.Protected()) != "auto_now" || !r.Conflicts() || !r.RepairsMain() || !r.Closes() || c.Tries(r) != 2 {
			t.Errorf("%s: auto mode does not turn everything on: %+v", kept, r)
		}
		if l := r.Level("secrets", c.Protected()); l != "propose" {
			t.Errorf("%s: a protected class has the level %s", kept, l)
		}
		if c.Routes[1].AutoMode {
			t.Error(kept, "the other project changed too")
		}
		if c, err = flip(t, file, 0, was, changes...); err != nil {
			t.Fatal(kept, err)
		}
		if r = c.Routes[0]; !r.SameSwitches(before.Routes[0]) || r.Level("code", nil) != "auto" || r.Closes() || r.Conflicts() || r.RepairsMain() {
			t.Errorf("%s: the switches are not as before: %+v", kept, r)
		}
		text, _ := os.ReadFile(file)
		if !strings.Contains(string(text), "# it was flaky") || kept != "in the file" && string(text) != automated {
			t.Errorf("%s: factory.yaml is now\n%s", kept, text)
		}
	}
}

// A run takes no new ticket after a change of the switches, so one without any effect must not count.
func TestASwitchBelowAutoModeChangesNothing(t *testing.T) {
	no, two, three := false, 2, 3
	auto := Route{AutoMode: true, Recover: &two}
	below := auto
	below.RepairMain, below.ResolveConflicts, below.CloseTicket, below.Autonomy = true, true, &no, "auto"
	if !auto.SameSwitches(below) {
		t.Error("auto mode covers these switches")
	}
	tries, off := auto, below
	tries.Recover, off.AutoMode = &three, false
	if auto.SameSwitches(tries) || below.SameSwitches(off) || off.SameSwitches(Route{Recover: &two}) {
		t.Error("control: a change with an effect counts")
	}
}

func TestAutoModeTurnsRecoveryOn(t *testing.T) {
	none := 0
	c := &Config{}
	if n := c.Tries(Route{Recover: &none}); n != 0 {
		t.Error(n, "tries without auto mode")
	}
	if n := c.Tries(Route{Recover: &none, AutoMode: true}); n != 3 {
		t.Error(n, "tries with auto mode")
	}
}

func TestSwitchesThatAreRefused(t *testing.T) {
	three, six := 3, 6
	all := []string{"resolve_conflicts", "auto_now"}
	for name, c := range map[string]struct {
		can  []string
		text string
		a    Automation
		want string
	}{
		"control":           {all, automated, Automation{Recover: &three, Conflicts: true, Merge: "auto_now", Close: true, Auto: true}, ""},
		"too many tries":    {all, automated, Automation{Recover: &six, Merge: "auto"}, "from 0 to 5"},
		"nobody merges":     {all, automated, Automation{}, "choose who merges"},
		"an unknown level":  {all, automated, Automation{Merge: "yes"}, "no way to merge"},
		"no conflicts yet":  {nil, automated, Automation{Merge: "auto", Conflicts: true}, "cannot solve merge conflicts yet"},
		"no merge yet":      {nil, automated, Automation{Merge: "auto_now"}, "cannot merge as soon as"},
		"half of auto mode": {all[:1], automated, Automation{Merge: "auto", Auto: true}, "does not have both yet"},
		"forbidden here":    {all, automated + "allow_auto_mode: false\n", Automation{Merge: "auto", Auto: true}, "allow_auto_mode is false"},
	} {
		can(t, c.can...)
		_, err := flip(t, placed(t, c.text), 0, c.a)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCompanyFileDecidesAboutAutoMode(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	for name, c := range map[string]struct {
		base, ours string
		ok         bool
	}{
		"silent":            {"", "", false},
		"forbids":           {"allow_auto_mode: false\n", "", false},
		"allows":            {"allow_auto_mode: true\n", "", true},
		"allowed by itself": {"", "allow_auto_mode: true\n", false},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "base.yaml"), []byte("version: 1\n"+c.base), 0o600)
		file := filepath.Join(dir, "factory.yaml")
		os.WriteFile(file, []byte("extends: base.yaml\n"+automated+c.ours), 0o600)
		if _, err := Load(file); (err == nil) != (c.ours == "") {
			t.Fatal(name, err)
		} else if err != nil {
			continue
		}
		for what, a := range map[string]Automation{"auto mode": {Merge: "auto", Auto: true}, "merge at once": {Merge: "auto_now"}} {
			if _, err := flip(t, file, 0, a); (err == nil) != c.ok {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		if _, err := flip(t, file, 0, Automation{Merge: "propose", Conflicts: true, Close: true}); err != nil {
			t.Errorf("%s: a switch that merges nothing: %v", name, err)
		}
	}
}

func TestANewProjectMergesNothingAlone(t *testing.T) {
	can(t)
	file := placed(t, automated)
	rev, _ := Revision(file)
	p := &Project{Name: "New", From: "tickets", Labels: []string{"new"}, To: "forge", Repos: []string{"shop/new"}, Level: "propose"}
	d, err := EditProject(file, rev, -1, p)
	if err != nil {
		t.Fatal(err)
	}
	if a := d.New.Routes[2].Automation(); a.Auto || a.Conflicts || a.Merge != "propose" || d.New.Routes[2].MayMerge() != 0 {
		t.Errorf("%+v", a)
	}
}

// The right to merge alone was given for these repos and checks, so the form of the project cannot
// carry it to others.
func TestAutoModeStaysWithItsRepos(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	file := placed(t, strings.Replace(automated, "autonomy: auto\n", "auto_mode: true\n", 1))
	c, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	rev, _ := Revision(file)
	p := c.Routes[0].Project()
	p.Name = "Shop"
	if _, err := EditProject(file, rev, 0, &p); err != nil {
		t.Error("only the name:", err)
	}
	p.Repos = []string{"shop/other"}
	if _, err := EditProject(file, rev, 0, &p); err == nil {
		t.Error("another repo got the right to merge alone")
	}
	p.Level = "propose"
	d, err := EditProject(file, rev, 0, &p)
	if err != nil {
		t.Fatal(err)
	}
	if d.New.Routes[0].MayMerge() != 0 {
		t.Error("the project still merges alone at the level propose")
	}
}

func TestChangesFileNamesAProject(t *testing.T) {
	for _, text := range []string{"automation: { route-000000000000: { auto_mode: true } }", "automation: { FOLDER: { to: { connection: other } } }", "automation: { FOLDER: 3 }", "automation: 3"} {
		file := placed(t, automated)
		c, _ := Load(file)
		changes := filepath.Join(t.TempDir(), "changes.yaml")
		os.WriteFile(changes, []byte(strings.ReplaceAll(text, "FOLDER", c.Folder(0))), 0o600)
		if _, err := Load(file, changes); err == nil {
			t.Error("this counts:", text)
		}
	}
}

// A run knows a project by what it connects. When that changes, the project is not found in the new file.
func TestAProjectThatIsNotFoundKeepsItsSwitches(t *testing.T) {
	can(t, "auto_now")
	for from, want := range map[string]string{
		"autonomy: observe":                          "observe",
		"autonomy: propose":                          "propose",
		"autonomy: auto":                             "propose",
		"autonomy: { default: auto, docs: observe }": "propose",
		"auto_mode: true":                            "propose",
	} {
		text := strings.Replace(strings.Replace(automated, "autonomy: auto", from, 1), "recover: 2", "recover: 0", 1)
		old, err := Load(placed(t, text))
		if err != nil {
			t.Fatal(err)
		}
		now, err := Load(placed(t, strings.Replace(text, "labels: [factory]", "labels: [factory, shop]", 1)))
		if err != nil {
			t.Fatal(err)
		}
		before := old.Routes[0].Autonomy
		next := old.Follow(now)
		r := next.Routes[0]
		if r.Level("code", nil) != want || r.MayMerge() != 0 || r.Closes() || next.Tries(r) != 0 {
			t.Errorf("%s: level %s, merges %d, closes %v, tries %d", from, r.Level("code", nil), r.MayMerge(), r.Closes(), next.Tries(r))
		}
		if strings.Contains(from, "docs") && r.Level("docs", nil) != "observe" {
			t.Error("the level of one class is lost")
		}
		if !reflect.DeepEqual(before, old.Routes[0].Autonomy) {
			t.Error("the settings of a job under way changed")
		}
	}
}

func TestFollowProtectsMoreClasses(t *testing.T) {
	c, n := &Config{ExtraProtected: []string{"a"}}, &Config{ExtraProtected: []string{"b"}}
	if got := c.Follow(n).ExtraProtected; !slices.Equal(got, []string{"a", "b"}) || len(c.ExtraProtected) != 1 {
		t.Error(got, c.ExtraProtected)
	}
	if c.Follow(&Config{}) != c {
		t.Error("a class lost its protection during a run")
	}
}

// Removing a project gives the ones behind it another number, and that is no new problem.
func TestAnOldProblemDoesNotKeepAProject(t *testing.T) {
	can(t)
	const conflicts = "    resolve_conflicts: true\n"
	file := placed(t, automated+conflicts)
	rev, _ := Revision(file)
	if _, err := EditProject(file, rev, 0, nil); err != nil {
		t.Error("project 1 cannot go because of project 2:", err)
	}
	file = placed(t, strings.Replace(automated, "    recover: 2 # it was flaky\n", conflicts, 1))
	if _, err := flip(t, file, 1, Automation{Conflicts: true, Close: true}); err == nil {
		t.Error("project 2 got the problem that project 1 has already")
	}
}
