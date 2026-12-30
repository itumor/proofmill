package results

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

// printed is what the command writes to standard output.
func printed(t *testing.T, e command.Env, args ...string) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	failed := run(t.Context(), e, args)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func TestProjectDaySpend(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		project string
		usd     float64
		guess   bool
	}{{"A", 1.25, false}, {"B", 7, false}, {"A", .5, true}, {"", 3, false}} {
		s := audit.ProjectSpend{Spend: audit.Spend{Role: "writer", Model: "m", Usage: contract.Usage{USD: x.usd, Measured: true, Estimated: x.guess}}, Project: x.project}
		if _, err := log.Append("me", "usage", "lone", s); err != nil { // no gate, so there is no ticket
			t.Fatal(err)
		}
	}
	e := command.Env{Data: dir, Config: &config.Config{Routes: []config.Route{route("A", "a/a"), route("B", "a/b"), route("C", "a/c")}}}
	for project, want := range map[string]string{"A": "1.75 US dollars (0.50 of it is an estimate, not billed)\n", "a": "1.75 US dollars (", "B": "7.00 US dollars\n", "C": "0.00 US dollars\n"} {
		if out, err := printed(t, e, "--project", project); err != nil || !strings.Contains(out, "(UTC): "+want) || !strings.Contains(out, ": 0\n") {
			t.Errorf("%s: %v, wanted %q in:\n%s", project, err, want, out)
		}
	}
	if out, err := printed(t, e); err != nil || strings.Contains(out, "Used today") {
		t.Errorf("all projects: %v\n%s", err, out)
	}
	if _, err := printed(t, e, "--project", "D"); err == nil {
		t.Error("a project that does not exist has an answer")
	}
	out, err := printed(t, e, "--project", "A", "--json")
	var got struct{ Today Day }
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Today.USD != 1.75 || !got.Today.Estimated {
		t.Errorf("%v: %s", err, out)
	}

	// Only this day (UTC) counts, whatever the clock of the reader says.
	at := func(when string) audit.Record {
		return audit.Record{Action: "usage", At: when, Detail: json.RawMessage(`{"usage":{"usd":2,"measured":true},"project":"A"}`)}
	}
	recs := []audit.Record{at("2027-01-03T23:59:59Z"), at("2027-01-04T00:00:01Z"), at("2027-01-04T23:00:00Z"), at("2027-01-05T00:00:00Z")}
	now := time.Date(2027, 1, 5, 1, 0, 0, 0, time.FixedZone("", 2*60*60))
	if d := Spent(recs, now, "A"); d.USD != 4 || d.Date != "2027-01-04" {
		t.Errorf("%+v", d)
	}
}

func TestProjectMoneyCause(t *testing.T) {
	for _, note := range []string{"", ", which holds an estimate that is not billed"} {
		reason := fmt.Sprintf("stopped: this project used 5.10 of 5.00 US dollars today%s (usd_per_project_day)", note)
		b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
		if c := one(t, cfg, begin.Add(time.Hour), start, "job.failed "+string(b)).Cause; c != projectMoney {
			t.Errorf("%q: %+v", reason, c)
		}
	}
}
