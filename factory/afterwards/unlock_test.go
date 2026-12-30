package afterwards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// later makes every answer in asked.json older, so that no test waits.
func (x *scene) later(d time.Duration) {
	x.t.Helper()
	all := AskedOf(x.env.Data)
	for k, a := range all {
		a.At = a.At.Add(-d)
		all[k] = a
	}
	b, _ := json.Marshal(all)
	if err := os.WriteFile(filepath.Join(x.env.Data, "asked.json"), b, 0o600); err != nil {
		x.t.Fatal(err)
	}
}

func (x *scene) locked() bool {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	return autonomy.Replay(recs, false).Locked(x.env.Config, x.env.Config.Routes[0]) != nil
}

func TestAGreenBranchEndsTheLock(t *testing.T) {
	const byMain = "main acme/app 8"
	for name, c := range map[string]struct {
		change func(*config.Config)
		causes []string
		ends   bool
	}{
		"only the main branch":        {nil, []string{byMain}, true},
		"two merges broke it":         {nil, []string{byMain, "main acme/app 9"}, true},
		"a change was taken back":     {nil, []string{"reverted acme/app#8"}, false},
		"both":                        {nil, []string{byMain, "reverted acme/app#8"}, false},
		"a release broke":             {nil, []string{"broken acme/app acme/app#8"}, false},
		"a cause of an older version": {nil, []string{""}, false},
		"not in auto mode":            {func(c *config.Config) { c.Routes[0].AutoMode = false }, []string{byMain}, false},
		"shared with one without it": {func(c *config.Config) {
			o := c.Routes[0]
			o.AutoMode, o.Name = false, "other"
			c.Routes = append(c.Routes, o)
		}, []string{byMain}, false},
	} {
		t.Run(name, func(t *testing.T) {
			x, commit := broke(t)
			settle = 10 * time.Minute // the scene turned the wait off, and sets it back at the end
			r := &x.env.Config.Routes[0]
			r.Autonomy, r.AutoMode = "auto_now", true
			if c.change != nil {
				c.change(x.env.Config)
			}
			s, err := Open(x.env)
			if err != nil {
				t.Fatal(err)
			}
			for _, cause := range c.causes {
				if err := autonomy.TurnOff(x.env.Config, nil, s.Record, jobName, cause, x.env.Config.Routes[0], "it broke"); err != nil {
					t.Fatal(err)
				}
			}
			look := func() {
				t.Helper()
				s, err := Open(x.env)
				if err != nil {
					t.Fatal(err)
				}
				l := &look{Session: s, asked: AskedOf(x.env.Data), forges: map[int]*remembering{}}
				if err := l.unlock(t.Context()); err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(l.asked)
				if err := os.WriteFile(filepath.Join(x.env.Data, "asked.json"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			look()
			x.later(settle)
			look()
			if !x.locked() {
				t.Fatal("it merges again while the branch is broken")
			}
			delete(x.hub.Runs, commit)
			x.says(commit, check("test", "completed", "success"))
			look()
			if !x.locked() {
				t.Fatal("it did not wait for a check that begins late")
			}
			x.says(commit, check("test", "completed", "failure"))
			x.later(settle)
			look()
			x.says(commit, check("test", "completed", "success"))
			look()
			if !x.locked() {
				t.Fatal("the time before a new failure counted")
			}
			x.later(settle)
			tip := x.hub.Commit("acme/app", "main", map[string]string{"c": "3"})
			x.says(tip, check("test", "completed", "success"))
			look()
			if !x.locked() {
				t.Fatal("the time of an older commit counted")
			}
			x.later(settle)
			look()
			if x.locked() == c.ends {
				t.Errorf("locked: %v", x.locked())
			}
		})
	}
}

// The regular look of run --watch does it, and a look that merges nothing does not.
func TestTheLookEndsTheLock(t *testing.T) {
	x, commit := broke(t)
	settle = 10 * time.Minute // the scene turned the wait off, and sets it back at the end
	r := &x.env.Config.Routes[0]
	r.Autonomy, r.AutoMode = "auto_now", true
	s, err := Open(x.env)
	if err != nil {
		t.Fatal(err)
	}
	if err := autonomy.TurnOff(x.env.Config, nil, s.Record, jobName, "main acme/app 8", *r, "it broke"); err != nil {
		t.Fatal(err)
	}
	delete(x.hub.Runs, commit)
	x.says(commit, check("test", "completed", "success"))
	x.watch()
	x.later(settle)
	x.must()
	if !x.locked() {
		t.Fatal("a look that merges nothing ended the lock")
	}
	x.watch()
	if x.locked() {
		t.Error("the lock stays although the branch is green")
	}
}
