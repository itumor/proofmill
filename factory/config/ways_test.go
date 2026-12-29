package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// extended is a factory with one more way than the built-in one.
func extended(t *testing.T) {
	t.Helper()
	old := Built["model_choice"]
	Built["model_choice"] = []string{"other", "builtin", "exec"}
	t.Cleanup(func() { Built["model_choice"] = old })
}

const program = "exec:sh ./way.sh"

func TestWays(t *testing.T) {
	extended(t)
	for name, c := range map[string]struct{ text, writer, reviewer, wrong string }{
		"nothing said (control)": {"", "builtin", "builtin", ""},
		"for all":                {"  model_choice: { on: true, provider: other }\n", "other", "other", ""},
		"for one role":           {"  model_choice: { on: true, roles: { reviewer: other } }\n", "builtin", "other", ""},
		"back for one role":      {"  model_choice: { on: true, provider: other, roles: { reviewer: builtin } }\n", "other", "builtin", ""},
		"a program":              {"  model_choice: { on: true, provider: '" + program + "' }\n", program, program, ""},
		"misspelled":             {"  model_choice: { on: true, provider: othr }\n", "", "", "othr"},
		"misspelled for one":     {"  model_choice: { on: true, roles: { reviewer: othr } }\n", "", "", "The reviewer reaches its model with \"othr\""},
		"two at once":            {"  model_choice: { on: true, provider: [builtin, other] }\n", "", "", "takes one provider"},
		"no name of a role":      {"  model_choice: { on: true, roles: { '../x': other } }\n", "", "", "../x"},
	} {
		got, err := load(t, good+c.text)
		if err == nil {
			if p := strings.Join(got.Problems(), "\n"); p != "" && (c.wrong == "" || !strings.Contains(p, c.wrong)) || p == "" && c.wrong != "" {
				t.Errorf("%s: %q", name, p)
			}
			if c.wrong == "" && (got.Way("writer") != c.writer || got.Way("reviewer") != c.reviewer) {
				t.Errorf("%s: %v", name, got.Ways())
			}
		} else if c.wrong == "" || !strings.Contains(err.Error(), c.wrong) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEditWays(t *testing.T) {
	extended(t)
	base := two + "features:\n  # who thinks\n  model_choice: { on: true, provider: '" + program + "', prices: { m: { input: 1, output: 2 } } }\n"
	file, rev := written(t, base)
	changes := ChangesFile(t.TempDir())
	c := loaded(t, file)
	if got := c.Choices(); !slices.Equal(got, []string{"builtin", "other", program}) {
		t.Error(got)
	}
	d, err := EditWays(file, rev, map[string]string{EveryRole: "builtin", "reviewer": "other"}, changes)
	c = save(t, file, d, err)
	if d.Apart || c.Way("writer") != "builtin" || c.Way("reviewer") != "other" || exists(changes) {
		t.Error(c.Ways())
	}
	if !slices.Contains(c.Choices(), program) {
		t.Error("the program cannot be chosen again:", c.Choices())
	}
	if text, _ := os.ReadFile(file); !strings.Contains(string(text), "# who thinks") || !strings.Contains(string(text), "prices") {
		t.Errorf("%s", text)
	}
	d, err = EditWays(file, revision(t, file, changes), map[string]string{EveryRole: program}, changes)
	if c = save(t, file, d, err); !maps.Equal(c.Ways(), map[string]string{EveryRole: program}) {
		t.Error("the reviewer has no way of its own any more:", c.Ways())
	}
	rev = revision(t, file, changes)
	for name, bad := range map[string]map[string]string{
		"nothing chosen":       {"writer": "builtin"},
		"an unknown one":       {EveryRole: "nothing"},
		"a program of the web": {EveryRole: "exec:sh -c 'touch x'"},
		"a strange role":       {EveryRole: "builtin", "../x": "other"},
	} {
		if _, err := EditWays(file, rev, bad, changes); err == nil {
			t.Error("accepted:", name)
		}
	}
	// A file without the block gets one.
	file, rev = written(t, two)
	d, err = EditWays(file, rev, map[string]string{EveryRole: "other"}, changes)
	if c = save(t, file, d, err); c.Way("writer") != "other" || c.Limit("parallel") != 2 {
		t.Error(c.Ways())
	}
}

func TestWaysApart(t *testing.T) {
	extended(t)
	file, _ := written(t, two+"features:\n  model_choice: { on: true, programs: ['"+program+"'] }\n")
	changes := sealed(t, file)
	want := map[string]string{EveryRole: program, "reviewer": "other"}
	d, err := EditWays(file, revision(t, file, changes), want, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Write(filepath.Join(t.TempDir(), "old")); err != nil || !d.Apart {
		t.Fatal(err, d.Apart)
	}
	if c := loaded(t, file, changes); !maps.Equal(c.Ways(), want) {
		t.Error(c.Ways())
	}
	if c := loaded(t, file); c.Way("writer") != "builtin" {
		t.Error("control: the file itself changed:", c.Ways())
	}
	d, err = EditWays(file, revision(t, file, changes), map[string]string{EveryRole: "builtin"}, changes)
	if err != nil {
		t.Fatal(err)
	}
	d.Write(filepath.Join(t.TempDir(), "old"))
	if c := loaded(t, file, changes); !maps.Equal(c.Ways(), map[string]string{EveryRole: "builtin"}) {
		t.Error(c.Ways())
	}
	for text, want := range map[string]string{
		"ways: { reviewer: other }":               "",
		"ways: { '*': '" + program + "' }":        "",
		"ways: { '*': 'exec:sh -c true' }":        "does not stand in factory.yaml",
		"ways: { reviewer: 'exec:sh -c true' }":   "does not stand in factory.yaml",
		"ways: { reviewer: { provider: other } }": "must be the name",
		"ways: { '*': null }":                     "must be the name",
		"ways: { reviewer: nothing }":             "",
	} {
		os.WriteFile(changes, []byte(text), 0o600)
		if _, err := Load(file, changes); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	os.WriteFile(changes, []byte("ways: { reviewer: nothing }"), 0o600)
	if c := loaded(t, file, changes); !strings.Contains(strings.Join(c.Problems(), " "), "nothing") {
		t.Error("nobody says that the way does not exist")
	}
}

// Only what the ways are goes over to a run that is under way.
func TestWithWays(t *testing.T) {
	extended(t)
	old, _ := load(t, good+"  model_choice: { on: true, prices: { m: { input: 1, output: 2 } } }\n")
	now, _ := load(t, strings.Replace(good, "image: alpine", "image: other", 1)+"  model_choice: { on: true, provider: other, prices: { m: { input: 9, output: 9 } } }\n")
	next := *old
	next.Features = old.WithWays(now)
	if next.Way("writer") != "other" || old.Way("writer") != "builtin" {
		t.Error(next.Ways(), old.Ways())
	}
	if next.Features["sandbox"].Settings["image"] != "alpine" || len(next.Feature("model_choice").Settings["prices"].(map[string]any)) != 1 ||
		next.Feature("model_choice").Settings["prices"].(map[string]any)["m"].(map[string]any)["input"] == now.Feature("model_choice").Settings["prices"].(map[string]any)["m"].(map[string]any)["input"] {
		t.Error("more than the way changed:", next.Features)
	}
}

func TestAnOverlayKeepsTheWays(t *testing.T) {
	extended(t)
	base := good + "  model_choice: { on: true, provider: other }\n"
	if c, _, err := loadOverlay(t, base, "limits: { parallel: 1 }\n"); err != nil || c.Way("writer") != "other" {
		t.Error("control:", err)
	}
	for _, text := range []string{
		"features: { model_choice: { on: true, provider: builtin } }\n",
		"features: { model_choice: { on: true, provider: other, roles: { writer: builtin } } }\n",
		"features: { model_choice: { on: true, provider: other, roles: { writer: '" + program + "' } } }\n",
	} {
		if _, _, err := loadOverlay(t, base, text); err == nil {
			t.Error("a project went around the company file:", text)
		}
	}
}

func TestTranscriptDays(t *testing.T) {
	c, err := load(t, good)
	if err != nil || c.Limit("transcript_days") != 14 {
		t.Error("the default:", err, c.Limit("transcript_days"))
	}
	for text, ok := range map[string]bool{"0": true, "90": true, "-1": false, "1.5": false} {
		if c, err := load(t, good+"limits: { transcript_days: "+text+" }\n"); (err == nil) != ok {
			t.Error(text, err)
		} else if ok && text == "0" && c.Limit("transcript_days") != 0 {
			t.Error("0 means off")
		}
	}
}
