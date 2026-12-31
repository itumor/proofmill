package afterwards

import (
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// The look before each round writes down that a number is too low, and from then on nothing brings the dark
// back but an admin.
func TestALookEndsTheDark(t *testing.T) {
	var open []string
	old := autonomy.OpenConditions
	autonomy.OpenConditions = func(*config.Config, int, []audit.Record, time.Time) []string { return open }
	t.Cleanup(func() { autonomy.OpenConditions = old })
	x := newScene(t, "acme/app")
	x.env.Config.Routes[0].Mode = "dark"
	last := func() (action, detail string) {
		t.Helper()
		recs, err := x.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if strings.HasPrefix(r.Action, "dark.") {
				action, detail = r.Action, string(r.Detail)
			}
		}
		autonomy.Darken(x.env.Config, recs, time.Now()) // the settings are read again
		return action, detail
	}
	recs, _ := x.log.Records()
	if _, err := autonomy.GoDark(x.env.Config, 0, recs, func(action, job string, detail any) error {
		_, err := x.log.Append("admin", action, job, detail)
		return err
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	x.must()
	if got, _ := last(); got != "dark.on" || !x.env.Config.Routes[0].Dark {
		t.Fatal("control: it is dark:", got)
	}
	open = []string{"First try: 9 of 20."}
	x.must()
	if got, why := last(); got != "dark.off" || !strings.Contains(why, "9 of 20") {
		t.Error(got, why)
	}
	open = nil
	x.must()
	if got, _ := last(); got != "dark.off" || x.env.Config.Routes[0].Dark {
		t.Error("it came back by itself:", got)
	}
}
