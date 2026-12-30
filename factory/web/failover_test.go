package web

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

func TestModelsChangeKeepsTheChain(t *testing.T) {
	p, file := withModels(t)
	text := strings.Replace(tuned1, "model: big-one,", "model: big-one, models: [spare-one, last-one],", 1)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	p.s.reload()
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/models")
	if code, page := p.post(admin, "/setup/models", typed(form)); code != 200 || !strings.Contains(page, "Nothing") {
		t.Error("control, the same values:", code, page)
	}
	code, review := p.post(admin, "/setup/models", with(typed(form), "model1", "new-one"))
	if code != 200 || !strings.Contains(review, "keeps its further models: spare-one, last-one") {
		t.Fatal(code, review)
	}
	if code, page := p.post(admin, "/setup/models", with(carry(review), "step", "save")); code != 200 {
		t.Fatal(code, page)
	}
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Chain("writer"); !slices.Equal(got, []string{"new-one", "spare-one", "last-one"}) {
		t.Error(got)
	}
	if log, _ := os.ReadFile(audit.File(p.dir)); !strings.Contains(string(log), "spare-one, last-one") {
		t.Error("the log lacks the chain")
	}
}
