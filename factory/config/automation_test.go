package config

import "testing"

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
