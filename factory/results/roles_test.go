package results

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
)

// text is what a person reads of a report.
func text(r Report) string {
	var b strings.Builder
	r.Text(&b)
	return b.String()
}

// shows checks for a line with this name and exactly this value.
func shows(t *testing.T, text, name, value string) {
	t.Helper()
	for l := range strings.Lines(text) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), name+" "); ok && strings.TrimSpace(rest) == value {
			return
		}
	}
	t.Errorf("no line %q with %q in:\n%s", name, value, text)
}

func TestSumByRole(t *testing.T) {
	const (
		writer   = `usage {"role":"writer","model":"big","usage":{"usd":1.5,"measured":true}}`
		reviewer = `usage {"role":"reviewer","model":"small","usage":{"usd":0.25,"measured":true}}`
	)
	soon := begin.Add(time.Hour)
	r := Sum(Of(tape("a-app-1", start, writer, reviewer), cfg, soon), soon, 7, "")
	if want := []Role{{Role: "reviewer", Model: "small", Calls: 1, USD: .25}, {Role: "writer", Model: "big", Calls: 1, USD: 1.5}}; !slices.Equal(r.Roles, want) {
		t.Errorf("%+v, wanted %+v", r.Roles, want)
	}
	shows(t, text(r), "writer, big", "1 call, 1.50 US dollars")
	shows(t, text(r), "reviewer, small", "1 call, 0.25 US dollars")

	// The ticket began before the period. Only the record inside of it counts, and it is shown without a ticket.
	recs := tape("a-app-1", start, writer, writer)
	recs[2].At = begin.Add(10 * 24 * time.Hour).Format(time.RFC3339Nano)
	late := begin.Add(11 * 24 * time.Hour)
	jobs := Of(recs, cfg, late)
	r = Sum(jobs, late, 7, "shop")
	if r.Tickets != 0 || r.Cost.USD != 0 || len(r.Roles) != 1 || r.Roles[0].Calls != 1 {
		t.Errorf("%+v", r)
	}
	shows(t, text(r), "writer, big", "1 call, 1.50 US dollars")
	if r := Sum(jobs, late, 30, ""); len(r.Roles) != 1 || r.Roles[0].Calls != 2 || r.Roles[0].USD != 3 {
		t.Errorf("%+v", r.Roles)
	}
	if r := Sum(jobs, late, 30, "other"); len(r.Roles) != 0 {
		t.Errorf("another project has %+v", r.Roles)
	}
	if r := Sum(nil, late, 7, ""); r.Roles == nil || strings.Contains(text(r), "Model calls") {
		t.Errorf("without a call: %+v\n%s", r.Roles, text(r))
	}
}

func TestNoPriceLine(t *testing.T) {
	soon := begin.Add(time.Hour)
	got := text(Sum(Of(tape("a-app-1", start,
		`usage {"role":"planner","model":"p","usage":{"input_tokens":9}}`,
		`usage {"role":"writer","model":"mixed","usage":{"usd":2,"measured":true}}`,
		`usage {"role":"writer","model":"mixed","usage":{"input_tokens":9}}`,
		`usage {"role":"writer","model":"mixed","usage":{"input_tokens":9}}`,
		`usage {"role":"writer","model":"free","usage":{"input_tokens":9,"measured":true}}`,
		`usage {"role":"writer","model":"guess","usage":{"usd":3,"measured":true,"estimated":true}}`,
		`usage {"role":"writer","model":"most","usage":{"usd":4}}`,
		`usage {"role":"rest","model":"","usage":{"usd":1,"measured":true}}`,
		`usage {"role":"evil","model":"m\u001b[2J","usage":{"usd":1,"measured":true}}`,
		`usage {}`,
	), cfg, soon), soon, 7, ""))
	for name, value := range map[string]string{
		"planner, p":                      "1 call, no price",
		"writer, mixed":                   "3 calls, 2.00 US dollars, 2 calls have no price",
		"writer, free":                    "1 call, 0.00 US dollars",
		"writer, guess":                   "1 call, 3.00 US dollars (estimate, not billed)",
		"writer, most":                    "1 call, 4.00 US dollars (in part the highest possible price, because a worker did not say what it used)",
		"rest, model not known":           "1 call, 1.00 US dollars",
		"evil, m\uFFFD[2J":                "1 call, 1.00 US dollars",
		"role not known, model not known": "1 call, no price",
	} {
		shows(t, got, name, value)
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("a model moves the cursor: %q", got)
	}
}

// output runs the command `results` and returns what it prints.
func output(t *testing.T, data string, args ...string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	if err := command.All["results"].Run(context.Background(), command.Env{Config: cfg, Data: data}, args); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRolesInCommand(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	add := func(action string, detail any) {
		t.Helper()
		if _, err := log.Append("me", action, "a-app-1", detail); err != nil {
			t.Fatal(err)
		}
	}
	add("gate.start", map[string]bool{"allow": true})
	add("usage", audit.Spend{Role: "writer", Model: "big", Usage: contract.Usage{USD: 1.5, Measured: true}})
	add("usage", audit.Spend{Role: "writer", Model: "big", Usage: contract.Usage{USD: 2, Measured: true, Estimated: true}})
	add("usage", audit.Spend{Role: "reviewer", Model: "small", Usage: contract.Usage{InputTokens: 9}})

	got := output(t, data, "--days", "7")
	shows(t, got, "writer, big", "2 calls, 3.50 US dollars (2.00 of it is an estimate, not billed)")
	shows(t, got, "reviewer, small", "1 call, no price")

	var r struct{ Roles []Role }
	if err := json.Unmarshal([]byte(output(t, data, "--json")), &r); err != nil {
		t.Fatal(err)
	}
	want := []Role{{Role: "reviewer", Model: "small", Calls: 1, NoPrice: 1}, {Role: "writer", Model: "big", Calls: 2, USD: 3.5, Estimated: true}}
	if !slices.Equal(r.Roles, want) {
		t.Errorf("%+v, wanted %+v", r.Roles, want)
	}
}
