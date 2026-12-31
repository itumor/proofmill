package router

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/order"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/plan/ask"
	"github.com/itumor/proofmill/factory/ports"
)

//go:embed relations.md
var relationsPrompt string

// relations lets the model of the planner compare the ticket with the other open ones, once for each text, and
// writes into the log what it says. The order of the tickets reads it there. An empty state means that the job
// goes on, also when there is no answer: only a limit, a drain or the end of the run stops it here.
func (j *job) relations(ctx context.Context) (string, error) {
	// The factory itself writes the ticket of an update and of a first test, so they want nothing from others.
	if !j.route.Orchestrate || j.models == nil || j.sandbox == nil || j.update != nil || isBaseline(j.ticket.Key) {
		return "", nil
	}
	secret := func(title, body string) bool { return patch.FindSecret([]byte(title+"\n"+body), j.known()) != "" }
	if secret(j.ticket.Title, j.ticket.Body) {
		return "", nil
	}
	recs, err := j.log.Records()
	if err != nil {
		return "failed", err
	}
	others, done, err := order.Others(recs, j.cfg, time.Now(), j.ticket.Key, j.ticket.Title, j.ticket.Body)
	if err != nil {
		return "failed", err
	}
	others = slices.DeleteFunc(others, func(o order.Other) bool { return secret(o.Title, o.Body) })
	if done || len(others) == 0 {
		return "", nil
	}
	role, _ := j.cfg.Feature("plan").Settings["model"].(string)
	if role == "" {
		role = "planner"
	}
	w, err := j.models.Worker(role)
	if err != nil { // people write the plans of this project
		return "", nil
	}
	if err := j.ask(); err != nil {
		return "failed", err
	}
	j.goesOn()
	// A failure takes no try, because the ticket does not need the answer.
	answer, used, bad := j.compare(ctx, w, role, others)
	err = j.spent(ctx, used, bad)
	if bad != nil {
		if ctx.Err() != nil || errors.Is(err, audit.ErrLimit) { // not the fault of the model, so a later run asks again
			return "failed", err
		}
		answer.Relations, answer.Dropped, answer.Failed, err = []order.Relation{}, 0, j.withheld(bad.Error()), nil
	}
	if e := j.record(order.Compared, j.ticket.Key, answer); e != nil {
		return "failed", errors.Join(err, e)
	}
	if err != nil { // the answer reached the limit, and is paid for
		return "failed", err
	}
	return "", nil
}

// compare asks the model and drops each relation that names no other ticket or has no real quote.
func (j *job) compare(ctx context.Context, w ports.Worker, role string, others []order.Other) (out order.Answer, used contract.Usage, err error) {
	out = order.Answer{Text: contract.TextHash(j.ticket.Title, j.ticket.Body), Compared: len(others), Model: w.Model}
	dir, err := os.MkdirTemp("", "proofmill-relations-")
	if err != nil {
		return out, used, err
	}
	defer os.RemoveAll(dir)
	if err := os.Mkdir(filepath.Join(dir, "tickets"), 0o700); err != nil {
		return out, used, err
	}
	for i, o := range others {
		b, err := json.MarshalIndent(map[string]any{"key": o.Key, "title": o.Title, "body": o.Body, "older": o.Older}, "", "  ")
		if err != nil {
			return out, used, err
		}
		if err := os.WriteFile(filepath.Join(dir, "tickets", fmt.Sprintf("%d.json", i+1)), b, 0o600); err != nil {
			return out, used, err
		}
	}
	known := j.known()
	used, err = ask.Do(ctx, ask.Question{Sandbox: j.sandbox, Worker: w, Role: role, Ticket: j.ticket, Dir: dir,
		Prompt: relationsPrompt, Answer: "relations.json", Limits: j.cfg.WorkerLimits(),
		Take: func(b []byte) error {
			var in struct {
				Relations []order.Relation `json:"relations"`
			}
			if err := ask.JSON(b, &in); err != nil {
				return err
			}
			if in.Relations == nil {
				return errors.New("the list of relations is missing")
			}
			out.Relations, out.Dropped = []order.Relation{}, 0
			for i, r := range in.Relations {
				if r.Kind != order.Needs && r.Kind != order.Needed && r.Kind != order.Same {
					return fmt.Errorf("relation %d has a kind that is none of %s, %s and %s", i+1, order.Needs, order.Needed, order.Same)
				}
				if !j.proven(r, others, known) {
					out.Dropped++
				} else if r.Quote = oneLine(r.Quote); !slices.Contains(out.Relations, r) {
					out.Relations = append(out.Relations, r)
				}
			}
			return nil
		}})
	return out, used, err
}

// proven says whether the quote of a relation stands in the ticket that would wait and may be shown in a reason.
func (j *job) proven(r order.Relation, others []order.Other, known []string) bool {
	i := slices.IndexFunc(others, func(o order.Other) bool { return o.Key == r.Ticket })
	if i < 0 {
		return false
	}
	title, body := j.ticket.Title, j.ticket.Body
	if r.Kind == order.Needed || r.Kind == order.Same && !others[i].Older {
		title, body = others[i].Title, others[i].Body
	}
	// Hidden characters could split a secret, and the reason around the quote could complete one.
	return order.Proven(r.Quote, title, body) && Visible(r.Quote) == r.Quote &&
		patch.FindSecret([]byte(r.Why()+" "+inOrder), known) == ""
}
