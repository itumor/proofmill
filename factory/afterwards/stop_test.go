package afterwards

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

// registered names the providers that the settings of a scene need to be without a mistake.
func registered(t *testing.T) {
	trackers, forges := config.Trackers, config.Forges
	config.Trackers, config.Forges = []string{"github"}, []string{"github"}
	gates, sandbox := config.Built["gates"], config.Built["sandbox"]
	config.Built["gates"], config.Built["sandbox"] = []string{"builtin"}, []string{"docker"}
	t.Cleanup(func() {
		config.Trackers, config.Forges, config.Built["gates"], config.Built["sandbox"] = trackers, forges, gates, sandbox
	})
}

// Directly before a merge, a stop and the newest switches of the project count.
func TestNothingMergesAfterAStop(t *testing.T) {
	registered(t)
	for name, c := range map[string]struct {
		change func(x *scene, next *config.Config) error
		merged bool
	}{
		"control":              {func(*scene, *config.Config) error { return nil }, true},
		"stopped":              {func(x *scene, _ *config.Config) error { return control.Stop(x.env.Data, "otto", false) }, false},
		"the switch is off":    {func(_ *scene, next *config.Config) error { next.Routes[0].Autonomy = "propose"; return nil }, false},
		"the project is gone":  {func(_ *scene, next *config.Config) error { next.Routes = nil; return nil }, false},
		"another setting":      {func(_ *scene, next *config.Config) error { next.Limits = config.Limits{"parallel": 1}; return nil }, true},
		"the file is not good": {nil, false},
		"another merge went wrong": {func(x *scene, c *config.Config) error {
			err := autonomy.TurnOff(c, nil, func(action, job string, detail any) error {
				_, err := x.log.Append("other", action, job, detail)
				return err
			}, "J-9", "main", c.Routes[0], "the main branch is broken")
			return err
		}, false},
	} {
		x := newScene(t, "acme/app")
		x.env.Config.Routes[0].Autonomy = "auto"
		if name == "another merge went wrong" {
			x.env.Config.Routes[0].Autonomy = "auto_now"
		}
		next := *x.env.Config
		next.Routes = append([]config.Route(nil), x.env.Config.Routes...)
		var broken error
		x.env.Load = func() (*config.Config, error) { return &next, broken }
		s, err := Open(x.env)
		if err != nil {
			t.Fatal(err)
		}
		l := &look{Session: s, asked: map[string]Asked{}, forges: map[int]*remembering{}}
		f, err := l.forge(0)
		if err != nil {
			t.Fatal(err)
		}
		if c.change == nil {
			broken = errors.New("a mistake")
		} else if err := c.change(x, &next); err != nil {
			t.Fatal(err)
		}
		id := path.Base(x.urls[0])
		state, err := f.State(t.Context(), "acme/app", id)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Merge(t.Context(), "acme/app", id, state.Head)
		if x.pull(x.urls[0]).Merged != c.merged || (err == nil) != c.merged {
			t.Errorf("%s: merged %v, problems %v: %v", name, x.pull(x.urls[0]).Merged, next.Problems(), err)
		}
		if _, may := settled(x.env); may && (name == "stopped" || c.change == nil) {
			t.Error(name, "a look would try to merge, and a refused merge counts against the request")
		}
	}
}

// earned gives the class code of the project the right to merge, and records a green request in each repo.
func earned(t *testing.T, x *scene, repos ...string) {
	t.Helper()
	x.env.Config.Routes[0].Autonomy = "auto"
	add := func(action, job string, detail obj) {
		detail["route"], detail["class"] = autonomy.RouteID(x.env.Config, x.env.Config.Routes[0]), "code"
		if _, err := x.log.Append("test", action, job, detail); err != nil {
			t.Fatal(err)
		}
	}
	opened := func(job, repo, id, head string) {
		add("autonomy.opened", job, obj{"level": "auto", "repo": repo, "id": id, "head": head, "green": true})
		add("job.opened", job, obj{})
	}
	for i := range autonomy.Needed { // the class has earned trust
		job, u := fmt.Sprint("old-", i), obj{"repo": "acme/app", "id": fmt.Sprint(100 + i), "head": "h", "would_merge": true, "merged": true}
		opened(job, "acme/app", fmt.Sprint(100+i), "h")
		add("autonomy.decision", job, u)
		add("autonomy.outcome", job, u)
	}
	add("autonomy.revert", "old-0", obj{"practised": true})
	f, err := router.Forge(ports.Env{Config: x.env.Config, Route: x.env.Config.Routes[0]})
	if err != nil {
		t.Fatal(err)
	}
	for i, u := range x.urls {
		st, err := f.State(t.Context(), repos[i], path.Base(u))
		if err != nil {
			t.Fatal(err)
		}
		opened(fmt.Sprint("new-", i), repos[i], path.Base(u), st.Head)
		x.hub.Checks[st.Head] = []map[string]any{{"name": "test", "status": "completed", "conclusion": "success"}}
	}
}

// A stop in the middle of a sweep holds back the rest, and does not count as a refusal by the forge.
func TestAStopDuringASweep(t *testing.T) {
	registered(t)
	for name, stops := range map[string]bool{"control": false, "stop": true} {
		repos := []string{"acme/app", "acme/lib"}
		x := newScene(t, repos...)
		earned(t, x, repos...)
		x.env.Load = func() (*config.Config, error) {
			if stops && x.pull(x.urls[0]).Merged {
				return x.env.Config, control.Stop(x.env.Data, "otto", false)
			}
			return x.env.Config, nil
		}
		did, err := Merge(t.Context(), x.env)
		if first, second := x.pull(x.urls[0]).Merged, x.pull(x.urls[1]).Merged; !first || second == stops {
			t.Errorf("%s: merged %v and %v: %q, %v", name, first, second, did, err)
		}
		recs, _ := x.log.Records()
		if slices.ContainsFunc(recs, func(r audit.Record) bool { return r.Action == "autonomy.merge_failed" }) {
			t.Error(name, "counts as a refusal by the forge")
		}
	}
}

// What somebody forbids while a round runs is asked directly before the merge.
func TestWhatMayMergeNow(t *testing.T) {
	registered(t)
	for name, c := range map[string]struct {
		role   string
		change func(*config.Config)
		merges bool
	}{
		"control":                 {"operator", func(*config.Config) {}, true},
		"a newly protected class": {"operator", func(n *config.Config) { n.ExtraProtected = []string{"code"} }, false},
		"another class":           {"operator", func(n *config.Config) { n.ExtraProtected = []string{"docs"} }, true},
		"other labels":            {"operator", func(n *config.Config) { n.Routes[0].From.Labels = []string{"other"} }, false},
		"a viewer":                {"viewer", func(*config.Config) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			x := newScene(t, "acme/app")
			x.env.Role = c.role
			earned(t, x, "acme/app")
			next := *x.env.Config
			next.Routes = slices.Clone(next.Routes)
			c.change(&next)
			x.env.Load = func() (*config.Config, error) { return &next, nil }
			if err := x.look(Options{Merge: true}); err != nil {
				t.Error(err)
			}
			if merged := x.pull(x.urls[0]).Merged; merged != c.merges {
				t.Errorf("merged %v, want %v", merged, c.merges)
			}
		})
	}
}
