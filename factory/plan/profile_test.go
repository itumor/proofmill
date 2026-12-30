package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestPlanProfile(t *testing.T) {
	in := ports.PlanIn{Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Author: "x", URL: "u"}}
	answer := func(profile string) string {
		return strings.Replace(text("main.go", "go test ./..."), `{"scope"`, `{"profile":"`+profile+`","scope"`, 1)
	}
	offer := func(p *planner) {
		p.env.Config.Models = map[string]config.Model{"docs-writer": {}}
		p.env.Config.Features["model_choice"].Settings["profiles"] = map[string]any{"docs": "docs-writer"}
	}

	// The plan of a person.
	p := planner{env: ports.Env{Config: &config.Config{Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{}}}}}}
	offer(&p)
	for name, ok := range map[string]bool{"": true, "docs": true, "handbook": false, "docs-writer": false} {
		given := good()
		given.Profile = name
		mine := in
		mine.Given = &given
		got, _, err := p.Plan(context.Background(), mine)
		if (err == nil) != ok || got.Profile != name {
			t.Errorf("%q: %q %v", name, got.Profile, err)
		}
		if err != nil && (!errors.Is(err, config.ErrProfile) || !ports.IsFinal(err) || !strings.Contains(err.Error(), name)) {
			t.Errorf("%q: %v", name, err)
		}
	}

	// The plan of a model, which hears of a wrong name and may try once more.
	f := &fake{answers: []string{answer("handbook"), answer("docs")}}
	p = fromModel(t, f)
	offer(&p)
	got, _, err := p.Plan(context.Background(), in)
	if err != nil || got.Profile != "docs" || len(f.runs) != 2 || !strings.Contains(f.runs[1].Feedback, "handbook") {
		t.Errorf("%+v %v", got, err)
	}
	if !strings.Contains(f.seen[0], "- `docs`\n") {
		t.Error("the planner does not know the names")
	}
	f = &fake{answers: []string{answer("handbook"), answer("handbook")}}
	p = fromModel(t, f)
	offer(&p)
	if _, _, err := p.Plan(context.Background(), in); !errors.Is(err, config.ErrProfile) || !ports.IsFinal(err) || !strings.Contains(err.Error(), "handbook") {
		t.Error(err)
	}

	// Without a table nobody mentions profiles.
	f = &fake{answers: []string{text("main.go", "go test ./...")}}
	if _, _, err := fromModel(t, f).Plan(context.Background(), in); err != nil || strings.Contains(strings.ToLower(f.seen[0]), "profile") {
		t.Error("the prompt changed:", err)
	}
}
