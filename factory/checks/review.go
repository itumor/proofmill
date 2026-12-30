package checks

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/plan/ask"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

//go:embed review.md
var reviewPrompt string

func init() {
	ports.Register("review_agent", "builtin", func(e ports.Env) (ports.Check, error) {
		p, err := packs.Load(e.Config.Dir, e.Route.Pack)
		return review{env: e, packs: p}, err
	})
}

// review asks another model than the writer's, in a new session. It sees the ticket and the diff.
type review struct {
	env   ports.Env
	packs []packs.Pack
}

// Finding is one defect that a reviewer reports.
type Finding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Problem  string `json:"problem"`
}

type verdict struct {
	Verdict  string    `json:"verdict"`
	Findings []Finding `json:"findings"`
}

func (v verdict) serious() (n int) {
	for _, f := range v.Findings {
		if f.Severity != "minor" {
			n++
		}
	}
	return
}

func (r review) role() string {
	if role, _ := r.env.Settings["model"].(string); role != "" {
		return role
	}
	return "reviewer"
}

func (r review) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	w, err := in.Models.Worker(r.role())
	if err != nil {
		_, asked := r.env.Config.Features["review_agent"]
		// A model that is there and cannot be used is a mistake in the config, not a missing model.
		if _, set := r.env.Config.Models[r.role()]; !asked && !set {
			return []contract.Evidence{{Name: "review", Result: "skipped", Summary: "no model has the role " + r.role()}}, contract.Usage{}, nil
		}
		return nil, contract.Usage{}, ports.Final(fmt.Errorf("the review has no model: %w", err))
	}
	if w.Model == in.WriterModel {
		return nil, contract.Usage{}, ports.Final(fmt.Errorf("the reviewer uses the same model as the writer: %s", w.Model))
	}
	v, used, err := r.ask(ctx, in, w)
	if err != nil {
		return nil, used, err
	}
	e := contract.Evidence{Name: "review", Result: "passed", Summary: fmt.Sprintf("%s: %s, %d findings", w.Model, v.Verdict, len(v.Findings))}
	var log strings.Builder
	items := make([]Finding, 0, len(v.Findings))
	for _, f := range v.Findings {
		items = append(items, Finding{File: clean(f.File), Line: f.Line, Severity: clean(f.Severity), Problem: clean(f.Problem)})
		fmt.Fprintf(&log, "%s %s:%d: %s\n", f.Severity, f.File, f.Line, strings.Join(strings.Fields(f.Problem), " "))
	}
	e.Log = clean(log.String())
	list, err := json.Marshal(items)
	if err != nil {
		return nil, used, fmt.Errorf("the findings of the review: %w", err)
	}
	e.Findings = string(list)
	if v.Verdict == "reject" || v.serious() > 0 {
		e.Result = "failed"
	}
	e.Summary = clean(e.Summary)
	return []contract.Evidence{e}, used, nil
}

func (r review) ask(ctx context.Context, in ports.CheckIn, w ports.Worker) (v verdict, used contract.Usage, err error) {
	dir, err := os.MkdirTemp("", "proofmill-review-")
	if err != nil {
		return v, used, err
	}
	defer os.RemoveAll(dir)
	diff := in.Patch
	if in.Clone != "" {
		if diff, err = textDiff(ctx, in.Clone); err != nil {
			return v, used, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "change.diff"), bytes.ReplaceAll(diff, []byte{0}, nil), 0o600); err != nil {
		return v, used, err
	}
	used, err = ask.Do(ctx, ask.Question{Sandbox: in.Sandbox, Worker: w, Role: r.role(), Ticket: in.Ticket, Dir: dir,
		Prompt: reviewPrompt + packs.Text(r.packs, "review"), Answer: "review.json",
		Limits: r.env.Config.WorkerLimits(),
		Take: func(b []byte) error {
			v = verdict{}
			if err := ask.JSON(b, &v); err != nil {
				return err
			}
			if v.Verdict == "" || v.Findings == nil {
				return errors.New("the verdict or the list of findings is missing")
			}
			if v.Verdict == "reject" && len(v.Findings) == 0 {
				return errors.New("a rejection needs a finding")
			}
			return contract.Validate("review_agent", "status.out", map[string]any{"state": "succeeded", "verdict": v.Verdict, "findings": v.Findings})
		}})
	return v, used, err
}
