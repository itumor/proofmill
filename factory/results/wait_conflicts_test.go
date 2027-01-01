package results

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
)

func TestAConflictWaitsForAPerson(t *testing.T) {
	waits := *cfg
	waits.Routes = []config.Route{route("Shop", "a/app")}
	waits.Routes[0].ResolveConflicts, waits.Routes[0].WaitWithConflicts = true, true
	without := waits
	without.Routes = slices.Clone(waits.Routes)
	without.Routes[0].WaitWithConflicts = false
	const (
		about = `{"repo":"a/app","url":"` + url + `","head":"h1","base":"b1","files":["docs/a.md","web/embed.go"]}`
		state = `request.state {"repo":"a/app","url":"` + url + `","state":"open","conflict":true}`
	)
	done := []string{start, plan, allowed, written, passed, opened, state, "conflict.waits " + about}
	with := func(more ...string) []string { return append(slices.Clone(done), more...) }
	soon := begin.Add(time.Hour)

	j := one(t, &waits, soon, done...)
	if j.Outcome != Waiting || !j.Needs() || len(j.Conflicts) != 1 || !slices.Equal(j.Conflicts[0].Files, []string{"docs/a.md", "web/embed.go"}) || j.Conflicts[0].Head != "h1" || j.Link != url {
		t.Errorf("%+v", j)
	}
	if !strings.Contains(j.Next, "waits for you, with a merge conflict in docs/a.md, web/embed.go.") || !strings.Contains(j.Next, "proofmill again a-app-1") {
		t.Error(j.Next)
	}
	if need := Need([]*Job{j}, soon, Recent); len(need) != 1 {
		t.Error("it is not in the list of what needs a person")
	}

	for name, c := range map[string]struct {
		lines []string
		cfg   *config.Config
		says  string
	}{
		"asked":                  {with("conflict.asked " + about), &waits, "because a person asked for it"},
		"solved":                 {with("conflict.asked "+about, "conflict.found "+about, "conflict.solved "+about), &waits, "in its next round"},
		"given up":               {with("conflict.found "+about, "conflict.kept "+about), &waits, "Solve it, or close"},
		"the conflict is gone":   {with(strings.Replace(state, "true", "false", 1)), &waits, "merge or close it"},
		"merged":                 {with(merged), &waits, "still waits for the checks"},
		"the setting is off":     {done, &without, "in its next round"},
		"asked about an old one": {with("conflict.asked " + strings.Replace(about, "b1", "b0", 1)), &waits, WithConflict},
	} {
		j := one(t, c.cfg, soon, c.lines...)
		if !strings.Contains(j.Note+j.Next, c.says) || (len(j.Conflicts) > 0) != (c.says == WithConflict) {
			t.Errorf("%s: %q, %+v", name, j.Note+j.Next, j.Conflicts)
		}
	}
}
