package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

// The step comes from a model, so the page shows it as text.
func TestRetryShowsLastStep(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	add := func(action string, detail any) {
		t.Helper()
		if _, err := p.s.log.Append("x", action, "J-1", detail); err != nil {
			t.Fatal(err)
		}
	}
	try := func(step string, n int, last string) {
		t.Helper()
		d := map[string]any{"step": step, "try": n, "limit": 5, "cause": "exit code 1"}
		if last != "" {
			d["last_step"] = last
		}
		add("recover", d)
	}
	// attempts is the page of the job without its records, which show every detail anyway.
	attempts := func() string {
		t.Helper()
		code, page := p.get(c, "/job?key=J-1")
		page, _, ok := strings.Cut(page, "<h2>Records</h2>")
		if code != 200 || !ok {
			t.Fatal(code, page)
		}
		return page
	}
	const label = "Last step before the failure: "
	add("gate.start", ports.Decision{Allow: true})
	add("gate.plan", ports.Decision{Allow: true})
	try("build", 1, "")
	if got := attempts(); strings.Contains(got, label) {
		t.Error("control: no step is known:\n", got)
	}
	try("build", 2, "says: <b>hi</b>")
	_, got, _ := strings.Cut(attempts(), "<h2>Attempts</h2>")
	if !strings.Contains(got, "try 2 of 5 at Build") || !strings.Contains(got, label+"says: &lt;b&gt;hi&lt;/b&gt;") || strings.Contains(got, "<b>hi") {
		t.Error("the step is missing or not escaped:\n", got)
	}
	add("round", map[string]any{"repo": "a/b", "refused": "outside the plan"})
	try("build", 3, "runs go")
	if got := attempts(); !strings.Contains(got, label+"runs go") {
		t.Error("the refusal before it hides the failed writer:\n", got)
	}
	add("conflict.found", map[string]any{"repo": "a/b"})
	try("conflict", 4, "reads both.go")
	if got := attempts(); !strings.Contains(got, label+"reads both.go") {
		t.Error("the step is missing at the conflict:\n", got)
	}
}
