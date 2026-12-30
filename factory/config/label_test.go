package config

import (
	"strings"
	"testing"
)

const labelled = good + `  model_choice: { on: true, labels: { "skill:docs": docs, "skill:text": docs, "skill:web": web } }
models:
  writer: { harness: stub, provider: stub, model: stub }
  docs: { harness: stub, provider: stub, model: stub }
  web: { harness: stub, provider: stub, model: stub }
`

func TestLabelsChooseTheWriter(t *testing.T) {
	c, err := load(t, labelled)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		labels string
		want   string
		say    []string // of the error
	}{
		{"", "writer", nil},
		{"factory,skill:other", "writer", nil},
		{"factory,skill:docs", "docs", nil},
		{"Skill:Docs", "docs", nil},
		{"skill:docs,skill:text", "docs", nil},
		{"skill:web,skill:docs", "", []string{`"skill:docs" selects docs`, `"skill:web" selects web`}},
	} {
		got, err := c.Writer(strings.Split(x.labels, ","))
		if got != x.want || (err != nil) != (x.say != nil) {
			t.Errorf("%s: %q %v", x.labels, got, err)
		}
		for _, s := range x.say {
			if err != nil && !strings.Contains(err.Error(), s) {
				t.Errorf("%s: %v does not say %s", x.labels, err, s)
			}
		}
	}
	if got, err := (&Config{}).Writer([]string{"skill:docs"}); got != "writer" || err != nil {
		t.Errorf("without a table: %q %v", got, err)
	}
}

func TestALabelNeedsAProfileInModels(t *testing.T) {
	defer func(old []string) { Built["model_choice"] = old }(Built["model_choice"])
	Built["model_choice"] = []string{"builtin"}
	for text, want := range map[string]string{
		labelled: "",
		strings.Replace(labelled, `"skill:docs": docs`, `"skill:docs": ghost`, 1): `Label "skill:docs" selects the profile "ghost", which is not in models.`,
	} {
		c, err := load(t, text)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(c.Problems(), "\n"); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if _, err := load(t, strings.Replace(labelled, `"skill:docs": docs`, `"skill:docs": [docs]`, 1)); err == nil {
		t.Error("a list was accepted as a profile")
	}
}
