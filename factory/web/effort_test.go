package web

import (
	"os"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestChooseTheEffort(t *testing.T) {
	p, file := withModels(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/models")
	for _, n := range []string{"0", "1", "2"} { // planner, writer, reviewer
		if !strings.Contains(form, `<label for="effort`+n+`">Thinking</label><select id="effort`+n+`" name="effort`+n+`" aria-describedby="h-effort`+n+`"><option value="">Default of the model</option><option value="low">low</option>`) {
			t.Error("no list for role", n)
		}
	}
	if !strings.Contains(form, "OpenCode takes no level.") || !strings.Contains(form, `<option value="ultra">ultra, only with Codex</option>`) {
		t.Error(form)
	}
	for name, x := range map[string][3]string{
		"another harness":  {"effort1", "ultra", "low, medium, high, xhigh, max"},
		"no level":         {"effort1", "high; id", "low, medium, high, xhigh, max"},
		"none in OpenCode": {"effort2", "high", "opencode takes no effort"},
	} {
		if code, page := p.post(admin, "/setup/models", with(typed(form), x[0], x[1])); code != 422 || !strings.Contains(page, x[2]) || !strings.Contains(page, `" selected>`+x[1]) {
			t.Errorf("%s: %d %s", name, code, page)
		}
	}
	save := func(level string) *config.Config {
		t.Helper()
		_, form := p.get(admin, "/setup/models")
		code, review := p.post(admin, "/setup/models", with(typed(form), "effort1", level))
		if code != 200 || !strings.Contains(review, "Writer, thinking") || !strings.Contains(review, "default of the model") {
			t.Fatal(code, review)
		}
		if _, page := p.post(admin, "/setup/models", with(carry(review), "step", "back")); level != "" && !strings.Contains(page, `<option value="`+level+`" selected>`) {
			t.Error("back lost the choice")
		}
		if code, page := p.post(admin, "/setup/models", with(carry(review), "step", "save")); code != 200 {
			t.Fatal(code, page)
		}
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := save("high"); c.Efforts["writer"] != "high" || len(c.Efforts) != 1 {
		t.Error(c.Efforts)
	}
	if log, _ := os.ReadFile(audit.File(p.dir)); !strings.Contains(string(log), `"effort":"high"`) {
		t.Error("the log lacks the level")
	}
	if c := save(""); len(c.Efforts) != 0 {
		t.Error(c.Efforts)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "effort") {
		t.Errorf("the setting stays: %s", b)
	}
}

func TestTheFormOffersTheLevelsOfAWay(t *testing.T) {
	ports.Describe("deep", ports.Way{Title: "Deep", Efforts: []string{"deep"}})
	p, file := withModels(t)
	config.Built["model_choice"] = []string{"builtin", "deep"}
	if err := os.WriteFile(file, []byte(strings.Replace(tuned1, "model_choice: { on: true }", "model_choice: { on: true, roles: { writer: deep } }", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	p.s.reload()
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/models")
	if !strings.Contains(form, `<option value="">Default of the model</option><option value="deep">deep</option></select>`) {
		t.Fatal(form)
	}
	for level, want := range map[string]int{"deep": 200, "high": 422} {
		if code, page := p.post(admin, "/setup/models", with(typed(form), "effort1", level)); code != want {
			t.Error(level, code, page)
		}
	}
}

func TestPagesShowTheEffort(t *testing.T) {
	p, file := withModels(t)
	if err := os.WriteFile(file, []byte(strings.Replace(tuned1, "model: big-one,", "model: big-one, effort: xhigh,", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	p.s.reload()
	usage := audit.ProjectSpend{Spend: audit.Spend{Role: "writer", Model: "big-one", Usage: contract.Usage{USD: 1, Measured: true}}}
	for _, d := range []any{usage, audit.EffortSpend{ProjectSpend: usage, Effort: "xhigh"}} {
		if _, err := p.s.log.Append("x", "usage", "J-1", d); err != nil {
			t.Fatal(err)
		}
	}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, setup := p.get(admin, "/setup")
	for _, want := range []string{"<td>big-one</td><td>xhigh</td>", "<td>other-one</td><td>default of the model</td>"} {
		if !strings.Contains(setup, want) {
			t.Errorf("Setup lacks %s: %s", want, setup)
		}
	}
	_, job := p.get(admin, "/job?key=J-1")
	for _, want := range []string{">writer, big-one<", ">writer, big-one, thinking xhigh<"} {
		if !strings.Contains(job, want) {
			t.Errorf("the job lacks %s: %s", want, job)
		}
	}
}
