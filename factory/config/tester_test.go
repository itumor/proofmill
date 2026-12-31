package config

import (
	"strings"
	"testing"
)

func TestTheTesterNeedsAModelOfItsOwn(t *testing.T) {
	reviewed(t)
	const file = good + `  model_choice: { on: true, tester: true, labels: { "skill:docs": docs }, profiles: { web: web-writer } }
models:
  writer: { harness: codex, provider: openai, model: w1, models: [w2] }
  docs: { harness: codex, provider: openai, model: d1 }
  web-writer: { harness: codex, provider: openai, model: p1 }
  tester: { harness: codex, provider: openai, model: t1 }
`
	for name, x := range map[string]struct {
		old, new string
		on       bool
		want     string // empty: no problem
	}{
		"a model of its own":      {"", "", true, ""},
		"not set":                 {"tester: true, ", "", false, ""},
		"off":                     {"tester: true", "tester: false", false, ""},
		"off and without a model": {"tester: true, labels", "labels", false, ""},
		"no model":                {"  tester: { harness: codex, provider: openai, model: t1 }\n", "", true, `the role "tester" is not in models`},
		"the model of the writer": {"model: t1", "model: w1", true, `The tester and the writer "writer" share the model openai/w1`},
		"a further one":           {"model: t1", "model: t1, models: [w2]", true, `"writer" share the model openai/w2`},
		"the writer of a label":   {"model: t1", "model: d1", true, `"docs" share the model openai/d1`},
		"the writer of a profile": {"model: t1", "model: p1", true, `"web-writer" share the model openai/p1`},
		"another provider":        {"provider: openai, model: t1", "provider: openai-compatible, url: 'http://127.0.0.1:1/v1', model: w1", true, ""},
	} {
		if !strings.Contains(file, x.old) {
			t.Fatal(name, "changes nothing")
		}
		c, err := load(t, strings.Replace(file, x.old, x.new, 1))
		if err != nil {
			t.Fatal(name, err)
		}
		if c.Tester() != x.on {
			t.Errorf("%s: on is %v", name, c.Tester())
		}
		p := c.Problems()
		if x.want == "" && len(p) != 0 || x.want != "" && (len(p) != 1 || !strings.Contains(p[0], x.want)) {
			t.Errorf("%s: %q", name, p)
		}
	}
	if _, err := load(t, strings.Replace(file, "tester: true", "tester: yes please", 1)); err == nil {
		t.Error("accepted a text")
	}
	if c, err := load(t, good); err != nil || c.Tester() {
		t.Error("the tester is on by itself:", err)
	}
}
