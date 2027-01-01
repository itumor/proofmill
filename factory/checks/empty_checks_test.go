package checks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// prepared is local with an image that is there.
type prepared struct{ *local }

func (prepared) Ready(context.Context, string) error { return nil }

const reads = "cat missing 2>/dev/null | while read -r f; do exit 1; done"

func TestProbeFindsChecksThatProveNothing(t *testing.T) {
	in := ports.CheckIn{Repo: "a/b", Image: "i", Sandbox: prepared{&local{}},
		Clone: patched(t, map[string]string{"api": "one\n"}, map[string]string{"api": "two\n"}),
		Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "fails before", Command: "grep two api"}, {Name: "reads nothing", Command: reads},
			{Name: "passes before", Command: "grep one api"}, {Name: "is there", Command: "test -f api"}}}}
	got, err := tests{runner: &runner{base: map[string]outcome{}}}.Probe(t.Context(), []ports.CheckIn{in}, false)
	if err != nil || len(got) != 1 || len(got[0]) != 4 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, one := range got[0] {
		if one.Check != in.Plan.AcceptanceChecks[i].Name || strings.HasPrefix(one.Empty, "proves nothing: it passes before it") != (i == 1) || one.Empty != "" && i != 1 {
			t.Errorf("%d: %+v", i, one)
		}
	}
}

// The judge runs each check with the change, and nothing of what ran before the writer.
func TestCheckTriedBeforeTheWriterIsNotTriedAgain(t *testing.T) {
	checks := []contract.Check{{Name: "real", Command: "grep two api"}, {Name: "empty", Command: reads}, {Name: "before", Command: "test -s api"}}
	for name, together := range map[string]bool{"one repo": false, "all repos together": true} {
		t.Run(name, func(t *testing.T) {
			box := &local{}
			var in []ports.CheckIn
			for _, repo := range []string{"team/app", "team/web"}[:map[bool]int{false: 1, true: 2}[together]] {
				in = append(in, ports.CheckIn{Repo: repo, Image: "i", Sandbox: prepared{box}, Plan: contract.Plan{AcceptanceChecks: checks},
					Clone: patched(t, map[string]string{"api": "one " + repo + "\n"}, map[string]string{"api": "two\n"})})
			}
			r := tests{runner: &runner{base: map[string]outcome{}}}
			if _, err := r.Probe(t.Context(), in, together); err != nil {
				t.Fatal(err)
			}
			// The first check fails on the base. The others pass there, and then run with nonsense and in an empty folder.
			if want := 7 * len(in); len(box.seen) != want {
				t.Fatalf("%d runs before the writer, want %d: %q", len(box.seen), want, box.seen)
			}
			box.seen = nil
			judge := func(r tests) []contract.Evidence {
				t.Helper()
				if !together {
					ev, _, err := r.Check(t.Context(), in[0])
					if err != nil {
						t.Fatal(err)
					}
					return ev
				}
				all, _, err := r.Together(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				return slices.Concat(all...)
			}
			ev := judge(r)
			if len(box.seen) != 3*len(in) {
				t.Errorf("the judge ran %q", box.seen)
			}
			// Its verdict is the one of a judge that knows nothing yet.
			fresh := judge(tests{runner: &runner{base: map[string]outcome{}}})
			if len(ev) != 3*len(in) || !slices.Equal(ev, fresh) || ev[0].Result != "passed" || ev[1].Result != "skipped" || !strings.HasPrefix(ev[1].Summary, "proves nothing: ") {
				t.Errorf("%+v\nwithout a try before: %+v", ev, fresh)
			}
		})
	}
}
