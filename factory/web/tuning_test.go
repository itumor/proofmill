package web

import (
	"context"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

const tuned1 = settings + `  model_choice: { on: true }
models:
  writer: { harness: claude-code, provider: anthropic, model: big-one, key: "env:PROOFMILL_TEST_MODEL" }
  reviewer: { harness: opencode, provider: openai-compatible, model: other-one, url: "https://models.example.com/v1", key: "env:PROOFMILL_TEST_OTHER" }
limits: { usd_per_run: 4 }
`

func withModels(t *testing.T) (*panel, string) {
	t.Helper()
	old := config.Built["model_choice"]
	config.Built["model_choice"] = []string{"builtin"}
	t.Cleanup(func() { config.Built["model_choice"] = old })
	t.Setenv("PROOFMILL_TEST_MODEL", "fake-"+"value-1")
	t.Setenv("PROOFMILL_TEST_OTHER", "fake-"+"value-2")
	p, file := withFile(t)
	if err := os.WriteFile(file, []byte(tuned1), 0o600); err != nil {
		t.Fatal(err)
	}
	p.s.reload()
	if p.s.broken {
		t.Fatal("the sample does not load")
	}
	return p, file
}

// typed adds the visible fields of the models form, which carry does not read.
func typed(form string) url.Values {
	v := carry(form)
	return with(v, "kind1", "claude-code anthropic", "model1", "big-one", "key1", "PROOFMILL_TEST_MODEL",
		"kind2", "opencode openai-compatible", "model2", "other-one", "key2", "PROOFMILL_TEST_OTHER", "url2", "https://models.example.com/v1", "step", "check")
}

func TestChangeLimits(t *testing.T) {
	p, file := withModels(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/limits")
	if !strings.Contains(form, "Empty means 4.") || !strings.Contains(form, `name="usd_per_run" value="4"`) || !strings.Contains(form, `name="parallel" value=""`) || !strings.Contains(form, "from its next job on") {
		t.Fatal(form)
	}
	fields := func(pairs ...string) url.Values {
		return with(with(carry(form), "usd_per_run", "4", "step", "check"), pairs...)
	}
	before, _ := os.ReadFile(file)
	for field, bad := range map[string][2]string{
		"parallel": {"0", "from 1 to 1000"}, "open_requests": {"1.5", "from 1 to 1000"}, "repair_rounds": {"-1", "from 0 to 100"},
		"usd_per_run": {"many", "from 0 to 100000"}, "usd_per_day": {"NaN", "from 0 to 1000000"},
	} {
		if code, page := p.post(admin, "/setup/limits", fields(field, bad[0])); code != 422 || !strings.Contains(page, bad[1]) || !strings.Contains(page, `role="alert"`) {
			t.Error(field, code, page)
		}
	}
	code, review := p.post(admin, "/setup/limits", fields("parallel", "3", "usd_per_run", ""))
	if code != 200 || !strings.Contains(review, "4, the default") || !strings.Contains(review, "from its next job on") {
		t.Fatal(code, review)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) || p.count("config.changed") != 0 {
		t.Fatal("the review changed something")
	}
	if code, page := p.post(admin, "/setup/limits", with(carry(review), "step", "back")); code != 200 || !strings.Contains(page, `name="parallel" value="3"`) {
		t.Error("back lost the values:", code, page)
	}
	if code, page := p.post(admin, "/setup/limits", with(carry(review), "step", "save")); code != 200 || !strings.Contains(page, "How this factory is set up") {
		t.Fatal(code, page)
	}
	c, err := config.Load(file)
	if _, own := c.Own("usd_per_run"); err != nil || c.Limit("parallel") != 3 || own {
		t.Error(err, c.Limits)
	}
	if code, page := p.post(admin, "/setup/limits", with(carry(review), "step", "save")); code != 409 || !strings.Contains(page, "changed since") {
		t.Error("a lost update:", code, page)
	}
	log, _ := os.ReadFile(audit.File(p.dir))
	if p.count("config.changed") != 1 || !strings.Contains(string(log), `"was"`) || !strings.Contains(string(log), `"usd_per_run":4`) || !strings.Contains(string(log), `"parallel":3`) {
		t.Error("the log lacks the old or the new values")
	}
}

func TestChangeModels(t *testing.T) {
	p, file := withModels(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/models")
	for _, want := range []string{`value="big-one"`, `value="PROOFMILL_TEST_OTHER"`, `value="claude-code anthropic" selected`, `<option value="">No model`} {
		if !strings.Contains(form, want) {
			t.Error("the form lacks", want)
		}
	}
	if strings.Contains(form, "fake-") || strings.Contains(form, `type="password"`) || strings.Contains(form, "codex anthropic") {
		t.Error("the form shows a key, asks for one or offers a pair that does not work")
	}
	for name, x := range map[string][]string{
		"a pair that does not work":     {"kind1", "codex anthropic"},
		"no such provider":              {"kind1", "claude-code nobody"},
		"a key in place of a name":      {"key1", "sk-" + "fake-0000"},
		"a variable of somebody else":   {"key1", "AWS_SECRET_ACCESS_KEY"},
		"the key goes to a new server":  {"url2", "https://elsewhere.example.net/v1"},
		"the key of another server":     {"key2", "PROOFMILL_TEST_MODEL"},
		"a login in the address":        {"url2", "https://user:" + "pass@models.example.com/v1"},
		"an address without protection": {"url2", "http://models.example.com/v1"},
		"no name of the model":          {"model1", ""},
		"markup":                        {"model1", "<script>x</script>"},
	} {
		if code, page := p.post(admin, "/setup/models", with(typed(form), x...)); code != 422 || !strings.Contains(page, `role="alert"`) || strings.Contains(page, "<script>x") {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, page := p.post(admin, "/setup/models", typed(form)); code != 200 || !strings.Contains(page, "Nothing") {
		t.Error("control, the same values:", code, page)
	}
	t.Setenv("PROOFMILL_TEST_NEW", "")
	code, review := p.post(admin, "/setup/models", with(typed(form), "model1", "new-one", "url2", "https://elsewhere.example.net/v1", "key2", "PROOFMILL_TEST_NEW"))
	for _, want := range []string{"big-one", "new-one", "models.example.com", "The factory will send the key in PROOFMILL_TEST_NEW to elsewhere.example.net", "PROOFMILL_TEST_NEW is not set"} {
		if code != 200 || !strings.Contains(review, want) {
			t.Error("the review lacks", want, code)
		}
	}
	if code, page := p.post(admin, "/setup/models", with(carry(review), "step", "save")); code != 200 || !strings.Contains(page, "new-one") {
		t.Fatal(code, page)
	}
	c, err := config.Load(file)
	if err != nil || c.Models["writer"].Model != "new-one" || c.Models["reviewer"].Key != "env:PROOFMILL_TEST_NEW" {
		t.Error(err, c.Models)
	}
	log, _ := os.ReadFile(audit.File(p.dir))
	if !strings.Contains(string(log), "big-one") || !strings.Contains(string(log), "PROOFMILL_TEST_NEW") || strings.Contains(string(log), "fake-") {
		t.Error("the log lacks the old or new model, or shows a key")
	}
}

func TestTheLoginSecretIsNoModelKey(t *testing.T) {
	p, _ := withModels(t)
	t.Setenv("PROOFMILL_TEST_LOGIN", "fake-"+"login")
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/models")
	fields := with(typed(form), "url2", "https://elsewhere.example.net/v1", "key2", "PROOFMILL_TEST_LOGIN")
	if code, _ := p.post(admin, "/setup/models", fields); code != 200 {
		t.Fatal("control:", code)
	}
	b, _ := os.ReadFile(p.dir + "/policy.yaml")
	os.WriteFile(p.dir+"/policy.yaml", []byte(strings.NewReplacer("version: 1\n", "version: 2\n", ", client_id:", ", client_secret: 'env:PROOFMILL_TEST_LOGIN', client_id:").Replace(string(b))), 0o600)
	if code, page := p.post(admin, "/setup/models", fields); code != 422 || !strings.Contains(page, "secret of the login") {
		t.Error(code)
	}
}

func TestTuningIsForAdmins(t *testing.T) {
	p, file := withModels(t)
	before, _ := os.ReadFile(file)
	for _, who := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		for _, path := range []string{"/setup/limits", "/setup/models"} {
			if code, _ := p.get(c, path); code != 403 {
				t.Error(who, path, code)
			}
			if code, _ := p.post(c, path, url.Values{"revision": {p.s.revision}, "step": {"save"}, "parallel": {"9"}}); code != 403 {
				t.Error(who, "post", path, code)
			}
		}
		if code, _ := p.post(c, "/setup/reset", url.Values{"revision": {p.s.revision}, "step": {"save"}}); code != 403 {
			t.Error(who, "reset", code)
		}
		if _, page := p.get(c, "/setup"); strings.Contains(page, "/setup/limits") || strings.Contains(page, "/setup/models") {
			t.Error(who, "sees the buttons")
		}
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("somebody without the role changed the file")
	}
}

// A file that nobody can write stands for the ConfigMap of the chart.
func TestReadOnlySettings(t *testing.T) {
	p, file := withModels(t)
	if os.Geteuid() == 0 {
		t.Skip("root writes every file")
	}
	if err := os.Chmod(file, 0o400); err != nil {
		t.Fatal(err)
	}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if _, page := p.get(admin, "/setup"); strings.Contains(page, "Go back to factory.yaml") {
		t.Error("control: there is nothing to go back from")
	}
	_, project := p.get(admin, "/setup/project")
	if code, page := p.post(admin, "/setup/project", with(carry(project), "name", "Docs", "from", "gh", "path", "docs/tickets", "to", "gh", "repos", "docs/site", "pack", "go", "level", "propose", "step", "check")); code != 422 || !strings.Contains(page, "cannot write factory.yaml here") {
		t.Error("a project that nobody can save:", code, page)
	}
	_, form := p.get(admin, "/setup/limits")
	_, review := p.post(admin, "/setup/limits", with(carry(form), "usd_per_run", "2", "step", "check"))
	if !strings.Contains(review, "keeps this in the data folder") {
		t.Error("the review does not say where the change goes:", review)
	}
	code, setup := p.post(admin, "/setup/limits", with(carry(review), "step", "save"))
	if code != 200 || !strings.Contains(setup, "Changed in the panel, and not in factory.yaml: US dollars for each run") || p.s.config().Limit("usd_per_run") != 2 {
		t.Fatal(code, setup)
	}
	if b, _ := os.ReadFile(file); string(b) != tuned1 {
		t.Error("factory.yaml is another file")
	}
	// factory.yaml becomes one that the change does not fit: the page says so and still has the way back.
	os.Chmod(file, 0o600)
	os.WriteFile(config.ChangesFile(p.dir), []byte("limits: { parallel: 0 }\n"), 0o600)
	_, setup = p.get(admin, "/setup")
	if !strings.Contains(setup, "has a mistake") || !strings.Contains(setup, "Go back to factory.yaml") || p.s.config().Limit("usd_per_run") != 2 {
		t.Error("a broken change:", setup)
	}
	code, review = p.post(admin, "/setup/reset", with(carry(setup), "step", "check"))
	if code != 200 || !strings.Contains(review, "Go back to factory.yaml") {
		t.Fatal(code, review)
	}
	if _, err := os.Stat(config.ChangesFile(p.dir)); err != nil {
		t.Error("the review removed the changes")
	}
	if code, setup = p.post(admin, "/setup/reset", with(carry(review), "step", "save")); code != 200 || strings.Contains(setup, "has a mistake") || p.s.config().Limit("usd_per_run") != 4 {
		t.Error("not back:", code, setup)
	}
	if _, err := os.Stat(config.ChangesFile(p.dir)); !os.IsNotExist(err) {
		t.Error("the changes are still there")
	}
}

// What a company file fixed stays, also when the panel asks for more.
func TestCompanyLimitsInThePanel(t *testing.T) {
	p, file := withModels(t)
	base := p.dir + "/company.yaml"
	os.WriteFile(base, []byte(tuned1), 0o600)
	os.WriteFile(file, []byte("version: 1\nextends: company.yaml\nlimits: { usd_per_run: 3 }\n"), 0o600)
	p.s.reload()
	if p.s.broken {
		t.Fatal("the sample does not load")
	}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/limits")
	if code, page := p.post(admin, "/setup/limits", with(carry(form), "usd_per_run", "5", "step", "check")); code != 422 {
		t.Error("looser than the company file:", code, page)
	}
	if code, page := p.post(admin, "/setup/limits", with(carry(form), "none_usd_per_run", "on", "step", "check")); code != 422 || !strings.Contains(page, "can only go down") {
		t.Error("no limit against the company file:", code, page)
	}
	if code, page := p.post(admin, "/setup/limits", with(carry(form), "usd_per_run", "2", "step", "check")); code != 200 {
		t.Error("control, tighter:", code, page)
	}
	_, form = p.get(admin, "/setup/models")
	if code, _ := p.post(admin, "/setup/models", with(typed(form), "model1", "cheap-one")); code != 422 {
		t.Error("a model of the company file:", code)
	}
}

func TestNoLimitInThePanel(t *testing.T) {
	p, file := withModels(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/limits")
	for name, want := range map[string]bool{"parallel": true, "open_requests": true, "usd_per_run": true, "usd_per_day": true, "repair_rounds": false, "worker_memory_mb": false} {
		if strings.Contains(form, `name="none_`+name+`"`) != want || strings.Contains(form, `checked name="none_`+name) {
			t.Error(name, "has the wrong choice")
		}
	}
	for _, want := range []string{"up to 4 CPUs and 4096 MB at its peak", "with 2 CPUs and 2048 MB each", "would go round for ever", `placeholder="1024"`} {
		if !strings.Contains(form, want) {
			t.Error("the form lacks", want)
		}
	}
	// The box wins over the number that still stands in the field.
	all := with(carry(form), "usd_per_run", "4", "none_usd_per_run", "on", "none_usd_per_day", "on", "none_parallel", "on", "none_open_requests", "on", "worker_memory_mb", "8192", "step", "check")
	code, review := p.post(admin, "/setup/limits", all)
	for _, want := range []string{"no limit", "nothing in the factory stops the cost", "Every waiting job starts at once", "up to 4 CPUs and 8192 MB", "8192"} {
		if code != 200 || !strings.Contains(review, want) {
			t.Error("the review lacks", want, code)
		}
	}
	for field, want := range map[string]string{"none_usd_per_run": "whole amount of the day", "none_usd_per_day": "Only each job has its limit"} {
		if _, one := p.post(admin, "/setup/limits", with(carry(form), field, "on", "step", "check")); !strings.Contains(one, want) || strings.Contains(one, "nothing in the factory") {
			t.Error("the review of", field, "lacks", want)
		}
	}
	if strings.Contains(review, "Inf") {
		t.Error("the review shows a sign for infinity")
	}
	if code, back := p.post(admin, "/setup/limits", with(carry(review), "step", "back")); code != 200 || !strings.Contains(back, `checked name="none_usd_per_day"`) {
		t.Error("back lost the choice:", code)
	}
	// No limit for the repair rounds, typed by hand into the request.
	if code, _ := p.post(admin, "/setup/limits", with(all, "none_repair_rounds", "on", "repair_rounds", "Inf")); code != 422 {
		t.Error("repair rounds without an end:", code)
	}
	if code, _ := p.post(admin, "/setup/limits", with(all, "none_usd_per_day", "", "usd_per_day", "Inf")); code != 422 {
		t.Error("infinity as a number:", code)
	}
	code, setup := p.post(admin, "/setup/limits", with(carry(review), "step", "save"))
	c, err := config.Load(file)
	if code != 200 || err != nil || !math.IsInf(c.Limit("usd_per_day"), 1) || c.WorkerLimits().MemoryMB != 8192 || strings.Count(setup, "no limit") < 4 {
		t.Fatal(code, err, c.Limits)
	}
	log, _ := os.ReadFile(audit.File(p.dir))
	if p.count("config.changed") != 1 || !strings.Contains(string(log), `"usd_per_day":"none"`) {
		t.Error("the log lacks the change")
	}
	_, cost := p.get(admin, "/cost")
	if !strings.Contains(cost, "0.00 US dollars used today, no limit") || !strings.Contains(cost, "A single job has no limit") || strings.Contains(cost, "Inf") {
		t.Error(cost)
	}
	_, form = p.get(admin, "/setup/limits")
	if !strings.Contains(form, `checked name="none_usd_per_day"`) {
		t.Error("the form forgot the choice")
	}
	// Tighter again, without a warning.
	if code, review = p.post(admin, "/setup/limits", with(carry(form), "usd_per_run", "4", "usd_per_day", "9", "open_requests", "", "parallel", "2", "step", "check")); code != 200 || strings.Contains(review, "stops the cost") {
		t.Error(code, review)
	}
}

// The panel starts also when changes.yaml does not fit factory.yaml any more. The number of days that
// somebody chose is unknown then, so the panel removes nothing.
func TestBrokenChangesRemoveNoTranscript(t *testing.T) {
	for name, c := range map[string]struct {
		changes string
		kept    bool
	}{
		"longer":                    {"limits: { transcript_days: 90 }", true},
		"does not fit any more":     {"limits: { transcript_days: 90, gone: 1 }", true},
		"nothing changed (control)": {"", false},
	} {
		p, _ := withFile(t)
		if c.changes != "" {
			os.WriteFile(config.ChangesFile(p.dir), []byte(c.changes), 0o600)
		}
		file := filepath.Join(p.dir, "transcripts", "T-1", "writer.jsonl")
		old := time.Now().AddDate(0, 0, -20)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("{}"), 0o600), os.Chtimes(file, old, old)); err != nil {
			t.Fatal(err)
		}
		looked := make(chan bool, 1)
		p.s.look = func(context.Context, command.Env, afterwards.Options) error { looked <- true; return nil }
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { p.s.background(ctx, time.Hour); close(over) }()
		<-looked
		stop()
		<-over
		if _, err := os.Stat(file); (err == nil) != c.kept {
			t.Errorf("%s: kept %v, want %v", name, err == nil, c.kept)
		}
	}
}
