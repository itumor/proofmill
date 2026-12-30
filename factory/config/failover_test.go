package config

import (
	"slices"
	"strings"
	"testing"
)

const chained = good + `  review_agent: { on: true }
  model_choice: { on: true, labels: { "skill:docs": docs }, profiles: { web: web-writer } }
models:
  writer: { harness: codex, provider: openai, model: w1, models: [w2, w3] }
  docs: { harness: codex, provider: openai, model: d1 }
  web-writer: { harness: codex, provider: openai, model: p1 }
  reviewer: { harness: codex, provider: openai, model: r1, models: [r2] }
`

func reviewed(t *testing.T) {
	t.Helper()
	choice, review := Built["model_choice"], Built["review_agent"]
	Built["model_choice"], Built["review_agent"] = []string{"builtin"}, []string{"builtin"}
	t.Cleanup(func() { Built["model_choice"], Built["review_agent"] = choice, review })
}

func TestChain(t *testing.T) {
	reviewed(t)
	c, err := load(t, chained)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Chain("writer"); !slices.Equal(got, []string{"w1", "w2", "w3"}) {
		t.Error(got)
	}
	if got := c.Chain("docs"); !slices.Equal(got, []string{"d1"}) {
		t.Error(got)
	}
	if c.Chain("nobody") != nil || c.Failover() {
		t.Error("a role without a model has a chain, or failover is on by itself")
	}
	if on, err := load(t, strings.Replace(chained, "labels:", "failover: true, labels:", 1)); err != nil || !on.Failover() || !on.SameModels(c) {
		t.Error("the switch:", err)
	}
	if other, err := load(t, strings.Replace(chained, "[w2, w3]", "[w3, w2]", 1)); err != nil || other.SameModels(c) {
		t.Error("another order is another chain:", err)
	}
	for _, bad := range []string{"models: w2", "models: ['']", "models: [{ model: w2 }]"} {
		if _, err := load(t, strings.Replace(chained, "models: [w2, w3]", bad, 1)); err == nil {
			t.Error("accepted:", bad)
		}
	}
}

func TestTheReviewerSharesNoModelWithAWriter(t *testing.T) {
	reviewed(t)
	for name, x := range map[string]struct{ old, new, want string }{
		"nothing shared":          {"r2", "r3", ""},
		"the first writer":        {"[r2]", "[w1]", `the writer "writer" share the model openai/w1`},
		"a further one":           {"[r2]", "[w3]", `the writer "writer" share the model openai/w3`},
		"the reviewer in a chain": {"[w2, w3]", "[r1]", `the writer "writer" share the model openai/r1`},
		"the writer of a label":   {"[r2]", "[d1]", `the writer "docs" share the model openai/d1`},
		"the writer of a profile": {"[r2]", "[p1]", `the writer "web-writer" share the model openai/p1`},
		"no review":               {"review_agent: { on: true }", "review_agent: { on: false }", ""},
	} {
		text := strings.Replace(chained, x.old, x.new, 1)
		if name == "no review" {
			text = strings.Replace(text, "[r2]", "[w1]", 1)
		}
		c, err := load(t, text)
		if err != nil {
			t.Fatal(name, err)
		}
		got := strings.Join(c.Problems(), "\n")
		if (got == "") != (x.want == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestOverlayCountsTheChain(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "gates": {"builtin"}, "audit": {"builtin"}, "deeper_checks": {"builtin", "exec"},
		"request": {"builtin"}, "memory": {"builtin"}, "model_choice": {"builtin"}}
	t.Cleanup(func() { Built = was })
	base := baseText + "models:\n  writer: { harness: codex, provider: openai, model: w1, models: [w2] }\n"
	price := func(name string) string {
		return "features: { model_choice: { on: true, prices: { " + name + ": { input: 0, output: 0 } } } }\n"
	}
	for _, name := range []string{"w1", "w2"} {
		if _, _, err := loadOverlay(t, base, price(name)); err == nil || !strings.Contains(err.Error(), "prices."+name+" is about a model that the base uses") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := loadOverlay(t, base, price("own")); err != nil {
		t.Error("control, a model of the overlay:", err)
	}
	if _, _, err := loadOverlay(t, base, "models: { writer: { harness: codex, provider: openai, model: w1, models: [other] } }\n"); err == nil {
		t.Error("the overlay changed the chain of the base")
	}
}

func TestEditModelsKeepsTheChainApart(t *testing.T) {
	reviewed(t)
	file, _ := written(t, chained)
	changes := sealed(t, file)
	want := loaded(t, file).Models
	writer := want["writer"]
	writer.Model = "w9"
	want["writer"] = writer
	d, err := EditModels(file, revision(t, file, changes), want, changes)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.New.Chain("writer"); !slices.Equal(got, []string{"w9", "w2", "w3"}) {
		t.Error(got)
	}
	writer.Model = "r2" // the reviewer falls back to it
	want["writer"] = writer
	if _, err := EditModels(file, revision(t, file, changes), want, changes); err == nil || !strings.Contains(err.Error(), "share the model openai/r2") {
		t.Error(err)
	}
}
