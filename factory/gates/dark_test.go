package gates

import (
	"context"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

type broken struct{ guard }

func (*broken) MainCI(context.Context, string, string) (string, string, error) {
	return "failed", "https://git.example.com/ci/1", nil
}

// The dark can end between a merge and the checks of the main branch. Their answer still counts.
func TestTheLastMergeInTheDarkIsFollowed(t *testing.T) {
	ports.Register("gates", "silent", func(ports.Env) (ports.Gates, error) { return struct{ ports.Gates }{}, nil })
	r := config.Route{Mode: "dark"}
	r.To.Repos = []string{"acme/app"}
	c := &config.Config{Dir: t.TempDir(), Routes: []config.Route{r}, Features: map[string]config.Feature{
		"gates": {On: true, Settings: map[string]any{"provider": "silent"}}, "audit": {On: true}}}
	log, err := audit.Open(audit.File(c.Dir))
	if err != nil {
		t.Fatal(err)
	}
	route := autonomy.RouteID(c, r)
	at := map[string]any{"route": route, "repo": "acme/app", "id": "1", "head": "h", "merged": true}
	for _, x := range []struct {
		action string
		detail any
	}{
		{"autonomy.opened", autonomy.Opened{Key: autonomy.Key{Route: route, Class: "code"}, Level: "auto_now", Repo: "acme/app", ID: "1", Head: "h", Green: true}},
		{"job.opened", nil}, {"autonomy.merging", at}, {"autonomy.outcome", at},
	} {
		if _, err := log.Append("run", x.action, "J-1", x.detail); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Follow(t.Context(), command.Env{Config: c, Data: c.Dir, Actor: "run", Role: "operator"}, func(int) (ports.Forge, error) { return &broken{}, nil }, true); err != nil {
		t.Fatal(err)
	}
	recs, _ := log.Records()
	if autonomy.Replay(recs, false).Locked(c, r) == nil {
		t.Error("the main branch is broken after the last merge in the dark, and nobody wrote it down")
	}
}
