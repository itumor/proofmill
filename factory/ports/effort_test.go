package ports

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestAWayNamesItsLevels(t *testing.T) {
	for _, x := range []struct{ way, effort, want string }{
		{"guest", "deep", ""},
		{"guest", "high", "shallow, deep"}, // the levels of the way stand in place of those of the harness
		{"silent", "high", ""},
		{"silent", "deep", "low, medium, high, xhigh, max"},
		{"builtin", "deep", "low, medium, high, xhigh, max"},
	} {
		for _, settings := range []map[string]any{{"provider": x.way, "ready": true}, {"roles": map[string]any{"writer": x.way}, "ready": true}} {
			env, _ := factory(t, settings)
			w := ways["guest"]
			w.Efforts = []string{"shallow", "deep"}
			Describe("guest", w)
			env.Config.Features["review_agent"] = config.Feature{}
			env.Config.Models = map[string]config.Model{"writer": {Harness: "claude-code", Provider: "anthropic", Model: "m"}}
			env.Config.Efforts = map[string]string{"writer": x.effort}
			var unfit []string
			for _, r := range Reach(env) {
				unfit = append(unfit, r.Unfit...)
			}
			m, _, err := One[Models](env, "model_choice")
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Worker("writer")
			if got := strings.Join(unfit, "\n"); len(unfit) > 1 || (got == "") != (x.want == "") || !strings.Contains(got, x.want) || (err == nil) != (x.want == "") {
				t.Errorf("%+v: %q %v", x, got, err)
			}
		}
	}
}
