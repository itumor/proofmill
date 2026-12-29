package afterwards

import (
	"errors"
	"path"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
)

// Directly before a merge, a stop and the newest switches of the project count.
func TestNothingMergesAfterAStop(t *testing.T) {
	trackers, forges := config.Trackers, config.Forges
	config.Trackers, config.Forges = []string{"github"}, []string{"github"}
	gates, sandbox := config.Built["gates"], config.Built["sandbox"]
	config.Built["gates"], config.Built["sandbox"] = []string{"builtin"}, []string{"docker"}
	defer func() {
		config.Trackers, config.Forges, config.Built["gates"], config.Built["sandbox"] = trackers, forges, gates, sandbox
	}()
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
	} {
		x := newScene(t, "acme/app")
		x.env.Config.Routes[0].Autonomy = "auto"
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
