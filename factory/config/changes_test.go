package config

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

const envKey = "env:PROOFMILL_" + "MODEL_KEY"

// limitsOf is what a form sends when somebody changes nothing.
func limitsOf(c *Config) map[string]float64 {
	out := map[string]float64{}
	for _, r := range Ranges {
		if v, ok := c.Own(r.Name); ok {
			out[r.Name] = v
		}
	}
	return out
}

func loaded(t *testing.T, file string, changes ...string) *Config {
	t.Helper()
	c, err := Load(file, changes...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func revision(t *testing.T, file string, changes ...string) string {
	t.Helper()
	rev, err := Revision(file, changes...)
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

// sealed makes the file one that nobody can write, as a ConfigMap does.
func sealed(t *testing.T, file string) (changes string) {
	t.Helper()
	os.Chmod(file, 0o400)
	os.Chmod(filepath.Dir(file), 0o500)
	t.Cleanup(func() { os.Chmod(filepath.Dir(file), 0o700) })
	if writable(file) {
		t.Skip("this user can write everything")
	}
	return ChangesFile(t.TempDir())
}

func TestEditLimits(t *testing.T) {
	file, rev := written(t, two)
	changes := ChangesFile(t.TempDir())
	d, err := EditLimits(file, rev, map[string]float64{"usd_per_day": 7.5, "repair_rounds": 0}, changes)
	c := save(t, file, d, err)
	if d.Apart || c.Limit("parallel") != 4 || c.Limit("usd_per_day") != 7.5 || c.Limit("repair_rounds") != 0 || c.Limit("usd_per_run") != 5 {
		t.Errorf("%+v", c.Limits)
	}
	if exists(changes) {
		t.Error("the change is in two places")
	}
	if text, _ := os.ReadFile(file); !strings.Contains(string(text), "# the machines") || strings.Contains(string(text), "parallel") {
		t.Errorf("%s", text)
	}
	if _, err := EditLimits(file, rev, nil, changes); !errors.Is(err, ErrChanged) {
		t.Error("an old page changed a new file:", err)
	}
}

func TestLimitsHaveARange(t *testing.T) {
	file, rev := written(t, two)
	for _, r := range Ranges {
		for _, good := range []float64{r.Min, r.Max} {
			if _, err := EditLimits(file, rev, map[string]float64{r.Name: good}); err != nil {
				t.Errorf("control: %s %v: %v", r.Name, good, err)
			}
		}
		bad := []float64{r.Min - 1, r.Max + 1}
		if r.Whole {
			bad = append(bad, r.Min+0.5)
		}
		for _, v := range bad {
			if _, err := EditLimits(file, rev, map[string]float64{r.Name: v}); err == nil || err.Error() != r.Wrong().Error() {
				t.Errorf("%s %v: %v", r.Name, v, err)
			}
		}
	}
	if _, err := EditLimits(file, rev, map[string]float64{"other": 1}); err == nil {
		t.Error("an unknown limit")
	}
}

func TestEditModels(t *testing.T) {
	file, rev := written(t, two)
	writer := Model{Harness: "opencode", Provider: "anthropic", Model: "m", Key: envKey}
	reviewer := Model{Harness: "claude-code", Provider: "anthropic", Model: "other", Key: envKey}
	d, err := EditModels(file, rev, map[string]Model{"writer": writer, "reviewer": reviewer})
	if c := save(t, file, d, err); !maps.Equal(c.Models, map[string]Model{"writer": writer, "reviewer": reviewer}) {
		t.Errorf("%+v", c.Models)
	}
	d, err = EditModels(file, revision(t, file), map[string]Model{"writer": writer})
	if c := save(t, file, d, err); len(c.Models) != 1 {
		t.Errorf("%+v", c.Models)
	}
}

func TestEditModelsRefuses(t *testing.T) {
	Built["review_agent"] = []string{"builtin"}
	t.Cleanup(func() { delete(Built, "review_agent") })
	file, rev := written(t, strings.Replace(two, "limits:", "features:\n  audit: { on: true, otlp: 'env:PROOFMILL_"+"OTHER' }\nlimits:", 1))
	old := loaded(t, file)
	for want, change := range map[string]func(m map[string]Model){
		"": func(m map[string]Model) {
			m["writer"] = Model{"opencode", "anthropic", "n", "", "env:PROOFMILL_" + "NEW"}
		},
		"does not speak":         func(m map[string]Model) { m["writer"] = Model{"codex", "anthropic", "m", "", envKey} },
		"only for tests":         func(m map[string]Model) { m["planner"] = Model{Harness: "stub", Provider: "stub", Model: "m"} },
		"the name of the model":  func(m map[string]Model) { m["writer"] = Model{"opencode", "anthropic", "m'; id", "", envKey} },
		"needs the address":      func(m map[string]Model) { m["planner"] = Model{"codex", "openai-compatible", "m", "", ""} },
		"starts with PROOFMILL_": func(m map[string]Model) { m["planner"] = Model{"opencode", "anthropic", "x", "", "env:HOME"} },
		"a variable of its own":  func(m map[string]Model) { m["planner"] = Model{"codex", "openai", "x", "", envKey} },
		"must not go to other.test": func(m map[string]Model) {
			m["writer"] = Model{"opencode", "anthropic", "m", "https://other.test", envKey}
		},
		"must not go to api.openai.com": func(m map[string]Model) { m["writer"] = Model{"opencode", "openai", "m", "", envKey} },
		"the token of the connection gh": func(m map[string]Model) {
			m["planner"] = Model{"codex", "openai", "x", "", old.Connections["gh"].Token}
		},
		"a feature uses": func(m map[string]Model) { m["planner"] = Model{"codex", "openai", "x", "", "env:PROOFMILL_" + "OTHER"} },
		"start with https://": func(m map[string]Model) {
			m["planner"] = Model{"codex", "openai", "x", "http://other.test/v1", "env:PROOFMILL_" + "NEW"}
		},
		"without a login": func(m map[string]Model) {
			m["planner"] = Model{"codex", "openai-compatible", "x", "https://a:b@other.test/v1", ""}
		},
		"needs another model than the wr": func(m map[string]Model) { m["reviewer"] = m["writer"] },
	} {
		m := maps.Clone(old.Models)
		change(m)
		if _, err := EditModels(file, rev, m); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", want, err)
		}
	}
	// Two new roles in one form must not share a key for two servers either.
	m := maps.Clone(old.Models)
	m["planner"] = Model{"codex", "openai", "x", "", "env:PROOFMILL_" + "NEW"}
	m["reviewer"] = Model{"codex", "openai-compatible", "y", "https://other.test/v1", "env:PROOFMILL_" + "NEW"}
	if _, err := EditModels(file, rev, m); err == nil {
		t.Error("one new key goes to two servers")
	}
	if revision(t, file) != rev {
		t.Error("a refused change wrote the file")
	}
}

// Where factory.yaml comes from a ConfigMap, the change lies in the data folder.
func TestChangesApart(t *testing.T) {
	file, _ := written(t, two)
	changes := sealed(t, file)
	before, _ := os.ReadFile(file)
	put := func(want map[string]float64) *Config {
		t.Helper()
		d, err := EditLimits(file, revision(t, file, changes), want, changes)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Apart {
			t.Fatal("not apart")
		}
		if err := d.Write(filepath.Join(t.TempDir(), "old")); err != nil {
			t.Fatal(err)
		}
		return loaded(t, file, changes)
	}
	// parallel is 2 in the file. Empty means the default, and not what the file says.
	c := put(map[string]float64{"usd_per_day": 9})
	if c.Limit("parallel") != 4 || c.Limit("usd_per_day") != 9 || !slices.Equal(c.Changed(), []string{"limits.parallel", "limits.usd_per_day"}) {
		t.Errorf("%+v %v", c.Limits, c.Changed())
	}
	rev := revision(t, file, changes)
	d, err := EditModels(file, rev, map[string]Model{"writer": {"opencode", "anthropic", "n", "", envKey}}, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Write(filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	if c = loaded(t, file, changes); c.Models["writer"].Model != "n" || c.Limit("usd_per_day") != 9 {
		t.Errorf("%+v %+v", c.Models, c.Limits)
	}
	if _, err := EditLimits(file, rev, nil, changes); !errors.Is(err, ErrChanged) {
		t.Error("lost update:", err)
	}
	if c := loaded(t, file); c.Models["writer"].Model != "m" || len(c.Changed()) != 0 {
		t.Error("control: the file itself changed")
	}
	// A connection must not take the key of a model that only the changes name.
	d, err = EditModels(file, revision(t, file, changes), map[string]Model{"writer": {"opencode", "anthropic", "n", "", "env:PROOFMILL_" + "SECOND"}}, changes)
	if err != nil {
		t.Fatal(err)
	}
	d.Write(filepath.Join(t.TempDir(), "old"))
	stolen := &Connection{Type: "github", Token: "env:PROOFMILL_" + "SECOND"}
	if _, err := EditConnection(file, revision(t, file, changes), "x", stolen, changes); err == nil || !strings.Contains(err.Error(), "key of a model") {
		t.Error("a connection takes the key of a model:", err)
	}

	d, err = DropChanges(file, revision(t, file, changes), changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Write(filepath.Join(t.TempDir(), "old")); err != nil {
		t.Fatal(err)
	}
	if c := loaded(t, file, changes); exists(changes) || c.Limit("parallel") != 2 || c.Models["writer"].Model != "m" {
		t.Error("not back at the file")
	}
	// Back to the values of the file by hand leaves nothing behind either.
	put(map[string]float64{"parallel": 3})
	if put(map[string]float64{"parallel": 2}); exists(changes) {
		t.Error("a file without a change stays")
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("factory.yaml changed")
	}
}

// Once there is a changes file, a file that can be written again must not hide behind it.
func TestChangesStayInOnePlace(t *testing.T) {
	file, _ := written(t, two)
	changes := ChangesFile(t.TempDir())
	os.WriteFile(changes, []byte("limits: { parallel: 3 }\n"), 0o600)
	d, err := EditLimits(file, revision(t, file, changes), map[string]float64{"parallel": 5}, changes)
	if err != nil || !d.Apart || d.New.Limit("parallel") != 5 {
		t.Error(err)
	}
}

func TestChangesFileIsNarrow(t *testing.T) {
	file, _ := written(t, two)
	changes := ChangesFile(t.TempDir())
	for text, want := range map[string]string{
		"":                         "",
		"limits: { parallel: 3 }":  "",
		"models: { writer: null }": "",
		"models: { writer: { harness: codex, provider: openai, model: m, key: 'env:PROOFMILL_" + "X' } }": "",
		"routes: []":              "only entries of models, ways, limits and automation",
		"features: { gates: {} }": "only entries of models, ways, limits and automation",
		"limits: 3":               "only entries of models, ways, limits and automation",
		"[1]":                     "must be a block",
		"limits: { parallel: 0 }": "minimum",
		"limits: { parallel: [":   "not valid YAML",
		"limits: { other: 1 }":    "other",
		"models: { writer: { harness: codex, provider: openai, model: m, key: 'exec:id' } }": "starts with PROOFMILL_",
	} {
		os.WriteFile(changes, []byte(text), 0o600)
		if _, err := Load(file, changes); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// The rules of a company file hold for the file of a project and for the changes of the panel.
func TestTheCompanyFileHasTheLastWord(t *testing.T) {
	base := "version: 1\nmodels:\n  writer: { harness: opencode, provider: anthropic, model: m, key: '" + envKey + "' }\nlimits: { usd_per_day: 10 }\n"
	ours := "version: 1\nextends: base.yaml\nconnections:\n  t: { type: file, path: ./t }\n  gh: { type: gitea, url: https://git.example.com, token: 'env:PROOFMILL_" + "T' }\nroutes:\n  - from: { connection: t }\n    to: { connection: gh, repos: [a/b] }\nlimits: { usd_per_run: 2 }\n"
	for name, apart := range map[string]bool{"file": false, "changes": true} {
		t.Run(name, func(t *testing.T) {
			file, _ := written(t, ours)
			os.WriteFile(filepath.Join(filepath.Dir(file), "base.yaml"), []byte(base), 0o600)
			changes := ChangesFile(t.TempDir())
			if apart {
				changes = sealed(t, file)
			}
			rev := revision(t, file, changes)
			old := loaded(t, file, changes)
			if _, own := old.Own("usd_per_day"); own || old.Default("usd_per_day") != 10 || old.Default("parallel") != 4 {
				t.Error("the page would show a wrong default")
			}
			lower := limitsOf(old)
			lower["usd_per_day"] = 3
			d, err := EditLimits(file, rev, lower, changes)
			if err != nil || d.Apart != apart || d.New.Limit("usd_per_day") != 3 {
				t.Fatal("control:", err)
			}
			for limit, v := range map[string]float64{"usd_per_day": 11, "parallel": 5, "usd_per_run": 6} {
				higher := limitsOf(old)
				higher[limit] = v
				if _, err := EditLimits(file, rev, higher, changes); err == nil || !strings.Contains(err.Error(), "can only go down") {
					t.Errorf("%s got looser: %v", limit, err)
				}
			}
			m := maps.Clone(old.Models)
			m["planner"] = Model{"opencode", "anthropic", "p", "", "env:PROOFMILL_" + "OWN"}
			if _, err := EditModels(file, rev, m, changes); err != nil {
				t.Error("control:", err)
			}
			m["writer"] = Model{"opencode", "anthropic", "cheap", "", envKey}
			if _, err := EditModels(file, rev, m, changes); err == nil || !strings.Contains(err.Error(), "cannot change") {
				t.Error("another writer than the company's:", err)
			}
			if _, err := EditModels(file, rev, nil, changes); err == nil {
				t.Error("removed the company's writer")
			}
			// The company lowers its limit later. The change of the panel does not outlive that.
			if apart {
				os.WriteFile(changes, []byte("limits: { usd_per_day: 8 }\n"), 0o600)
				if loaded(t, file, changes); os.Chmod(filepath.Dir(file), 0o700) != nil {
					t.Fatal()
				}
				os.WriteFile(filepath.Join(filepath.Dir(file), "base.yaml"), []byte(strings.Replace(base, "10", "5", 1)), 0o600)
				if _, err := Load(file, changes); err == nil || !strings.Contains(err.Error(), "can only go down") {
					t.Error("the change is looser than the company file:", err)
				}
			}
		})
	}
}

// No limit is a word in the file, and a choice for some limits only.
func TestNoLimit(t *testing.T) {
	file, _ := written(t, two)
	for _, changes := range []string{ChangesFile(t.TempDir()), sealed(t, file)} {
		for _, r := range Ranges {
			want := map[string]float64{r.Name: math.Inf(1)}
			d, err := EditLimits(file, revision(t, file, changes), want, changes)
			if !r.None {
				if err == nil || err.Error() != r.Wrong().Error() || strings.Contains(err.Error(), "no limit") {
					t.Errorf("%s: %v", r.Name, err)
				}
				continue
			}
			if err != nil || !math.IsInf(d.New.Limit(r.Name), 1) || math.IsInf(d.Old.Limit(r.Name), 1) {
				t.Fatal(r.Name, err)
			}
			if b, err := json.Marshal(d.New.Limits); err != nil || !strings.Contains(string(b), `"`+r.Name+`":"none"`) {
				t.Errorf("%s: %s %v", r.Name, b, err)
			}
		}
	}
	file, rev := written(t, two)
	d, err := EditLimits(file, rev, map[string]float64{"usd_per_day": math.Inf(1)})
	c := save(t, file, d, err)
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "usd_per_day: none") || !math.IsInf(c.Limit("usd_per_day"), 1) {
		t.Errorf("%s", b)
	}
	if c.Limit("usd_per_run") != 5 {
		t.Error("another limit went too")
	}
}

func TestLimitsInTheFile(t *testing.T) {
	for text, good := range map[string]bool{
		"usd_per_day: none": true, "parallel: none": true, "worker_memory_mb: 8192": true, "worker_cpus: 0.5": true,
		"usd_per_day: .inf": false, "usd_per_day: all": false, "usd_per_day: 'no limit'": false, "repair_rounds: none": false,
		"worker_memory_mb: none": false, "worker_minutes: 0": false, "worker_minutes: 481": false, "check_cpus: 0": false, "check_memory_mb: 1.5": false, "check_minutes: 0": false, "check_minutes: 481": false, "check_minutes: 45": true,
	} {
		file, _ := written(t, regexp.MustCompile(`(?m)^limits:.*\n`).ReplaceAllString(two, "")+"limits: { "+text+" }\n")
		if _, err := Load(file); (err == nil) != good {
			t.Errorf("%s: %v", text, err)
		}
	}
	c := &Config{}
	if w := c.WorkerLimits(); w != (contract.Limits{CPU: 1, MemoryMB: 1024, TimeoutS: 600, USD: 5}) {
		t.Errorf("the defaults changed: %+v", w)
	}
	c.Limits = Limits{"worker_cpus": 6, "worker_memory_mb": 8192, "worker_minutes": 30, "usd_per_run": math.Inf(1)}
	if w := c.WorkerLimits(); w != (contract.Limits{CPU: 6, MemoryMB: 8192, TimeoutS: 1800, USD: contract.NoLimit}) {
		t.Errorf("%+v", w)
	}
	if cpus, mb := c.Peak(); cpus != 6 || mb != 8192 {
		t.Error("the larger one counts:", cpus, mb)
	}
	if cpus, mb := (&Config{}).Peak(); cpus != 4 || mb != 4096 {
		t.Error("two checks side by side:", cpus, mb)
	}
}
