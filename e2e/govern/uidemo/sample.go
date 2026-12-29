package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/trace"
)

type m = map[string]any

var (
	allow = ports.Decision{Allow: true, Reason: "role operator may start", Policy: "1"}
	merge = ports.Decision{Reason: "level propose: a person merges", Policy: "1"}
)

// history writes records with past times, which Log.Append cannot do.
type history struct {
	recs []audit.Record
	at   time.Time
	err  error
}

func (h *history) add(after time.Duration, action, job string, detail any) {
	d, err := json.Marshal(detail)
	if err != nil {
		h.err = err
		return
	}
	h.at = h.at.Add(after)
	r := audit.Record{Seq: len(h.recs) + 1, At: h.at.UTC().Format(time.RFC3339Nano), Actor: "otto@example.com", Action: action, Job: job, Detail: d}
	if len(h.recs) > 0 {
		r.Prev = h.recs[len(h.recs)-1].Hash
	}
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	r.Hash = hex.EncodeToString(sum[:])
	h.recs = append(h.recs, r)
}

func (h *history) usage(job, role, model string, usd float64) {
	h.add(20*time.Second, "usage", job, audit.Spend{Role: role, Model: model, Usage: contract.Usage{InputTokens: int64(usd * 90000), OutputTokens: int64(usd * 9000), USD: usd, Measured: true}})
}

func plan(scope, class string, files ...string) contract.Plan {
	return contract.Plan{Scope: scope, RiskClass: class, Changes: []contract.Change{{Repo: "shop/checkout", Files: files}},
		AcceptanceChecks: []contract.Check{{Name: "unit tests", Command: "go test ./..."}}, ExpectedResult: "The new test fails before the change and passes after it."}
}

func (h *history) planned(job string, p contract.Plan, usd float64) {
	h.add(3*time.Second, "gate.start", job, allow)
	h.usage(job, "planner", "claude-opus-5-5", usd)
	h.add(time.Second, "plan", job, m{"plan": p, "lessons": []string{"lessons/round-money-once.md"}})
}

func evidence(test, summary, review string) []contract.Evidence {
	e := []contract.Evidence{{Name: "patch", Result: "passed", Summary: "files in scope, no secret found, within size limits"},
		{Name: "plan: unit tests", Result: test, Summary: summary}}
	if test == "failed" {
		e[1].Log = "--- FAIL: TestTotal (0.00s)\n    total_test.go:31: got 10.01, want 10.00\nFAIL"
	}
	if review != "" {
		e = append(e, contract.Evidence{Name: "review", Result: "passed", Summary: review})
	}
	return e
}

func (h *history) round(job string, n int, refused string, files []string, e []contract.Evidence, usd float64) {
	h.usage(job, "writer", "claude-sonnet-5-5", usd)
	h.add(40*time.Second, "round", job, m{"repo": "shop/checkout", "round": n, "files": files, "evidence": e, "refused": refused})
}

func (h *history) opened(job string, number int) string {
	url := fmt.Sprintf("http://git.example.test:3000/shop/checkout/pulls/%d", number)
	h.usage(job, "reviewer", "claude-opus-5-5", .11)
	h.add(5*time.Second, "gate.merge", job, merge)
	h.add(time.Second, "job.opened", job, m{"result": m{"state": "opened", "requests": []string{url}}})
	return url
}

func end(reason string) any { return m{"result": m{"reason": reason}} }

// sample fills a new log with a month of invented work.
func sample(file string, c *config.Config) error {
	h := &history{at: time.Now().AddDate(0, 0, -27)}
	yes := ports.Decision{Allow: true, Reason: "by rule: plans of class code need no person", Policy: "1"}
	route := autonomy.RouteID(c, c.Routes[0])
	random := rand.New(rand.NewPCG(1, 2)) // the same month each time
	work := []string{"Return 404 for an unknown voucher", "Sort the catalog by name when prices are equal", "Reject a negative quantity", "Keep the basket when the session ends",
		"Show the delivery date in the summary", "Trim spaces around a postcode", "Stop the export at the last page", "Log the order number with each failure"}
	names := []string{"voucher.go", "catalog.go", "basket.go", "session.go", "summary.go", "address.go", "export.go", "order.go"}
	for i := range 26 {
		job := fmt.Sprintf("shop-checkout-%d", 101+i)
		k := i % len(work)
		class := "code"
		if i%3 == 2 {
			class = "docs"
		}
		h.planned(job, plan(work[k], class, names[k], "test/"+names[k]), .08+random.Float64()/8)
		h.add(time.Second, "gate.plan", job, yes)
		h.round(job, 0, "", []string{names[k], "test/" + names[k]}, evidence("passed", "exit code 0, before the change 1", "no finding"), .3+random.Float64()*1.4)
		id := fmt.Sprint(20 + i)
		h.add(time.Second, "autonomy.opened", job, m{"route": route, "class": class, "level": "shadow", "repo": "shop/checkout", "id": id, "head": "h", "green": true})
		h.opened(job, 20+i)
		h.add(time.Second, "autonomy.decision", job, m{"route": route, "repo": "shop/checkout", "id": id, "head": "h", "would_merge": true})
		if class == "docs" && i > 14 { // the factory merges what has earned it
			h.add(time.Second, "autonomy.merging", job, m{"route": route, "repo": "shop/checkout", "id": id, "head": "h"})
		}
		h.add(time.Hour, "autonomy.outcome", job, m{"route": route, "repo": "shop/checkout", "id": id, "merged": i != 9, "head": "h"})
		url, issue := fmt.Sprintf("http://git.example.test:3000/shop/checkout/pulls/%d", 20+i), fmt.Sprintf("http://git.example.test:3000/shop/checkout/issues/%d", 101+i)
		now := afterwards.Followed{Repo: "shop/checkout", URL: url, State: "closed"}
		if i != 9 {
			now.State, now.MergedAt, now.MergedBy = "merged", h.at, "rosa"
		}
		h.add(time.Second, "request.state", job, now)
		switch {
		case i == 9:
		case i == 25:
			h.add(time.Second, "ticket.failed", job, m{"url": issue, "requests": []string{url}, "reason": "cannot close the ticket: 403 Forbidden"})
		case i == 24:
			h.add(time.Second, "ticket.kept", job, m{"url": issue, "requests": []string{url}, "reason": "somebody opened the ticket again after the merge"})
		default:
			h.add(time.Second, "ticket.closed", job, m{"url": issue, "requests": []string{url}})
		}
		seen := afterwards.Seen{Job: job, Repo: "shop/checkout", Commit: strings.Repeat("a1", 20), Link: "http://git.example.test:3000/shop/checkout/commit/" + strings.Repeat("a1", 20)}
		switch {
		case i == 9 || i == 25: // closed, and the checks that are still to come
		case i == 24:
			seen.State, seen.Before, seen.Reason = "broken", "passed", "the checks of the merged commit failed on the target branch"
			seen.Log = "integration tests: failure Failing after 41s\n--- FAIL: TestCheckout (0.21s)\n    checkout_test.go:88: got status 500, want 200\nFAIL"
			h.add(11*time.Minute, "after.broken", job, seen)
		case i == 20:
			seen.State, seen.Before, seen.Reason = "unclear", "failed", "the checks of the target branch failed before this merge too, so they do not say whether this change broke something"
			h.add(11*time.Minute, "after.unclear", job, seen)
		case i == 15:
			back := "http://git.example.test:3000/shop/checkout/pulls/70"
			seen.State, seen.Before, seen.Reason = "broken", "passed", "the checks of the merged commit failed on the target branch"
			h.add(11*time.Minute, "after.broken", job, seen)
			h.add(time.Minute, "revert", job, m{"reverts": []afterwards.Reverted{{Repo: "shop/checkout", URL: back}}, "reason": "requested by otto@example.com"})
			h.add(time.Hour, "request.state", job, afterwards.Followed{Repo: "shop/checkout", URL: back, State: "merged", MergedAt: h.at, MergedBy: "rosa", Reverts: true})
		default:
			seen.State = "healthy"
			h.add(11*time.Minute, "after.healthy", job, seen)
		}
		h.at = h.at.Add(time.Duration(18+random.IntN(8)) * time.Hour)
	}
	h.at = time.Now().Add(-50 * time.Minute)

	h.planned("shop-checkout-127", plan("Delete the test file that is flaky", "code", "retry.go"), .10)
	h.add(time.Second, "gate.plan", "shop-checkout-127", yes)
	for n := range 3 {
		h.round("shop-checkout-127", n, `refused: "retry_test.go" is outside the plan`, nil, nil, .41)
	}
	h.add(time.Second, "job.refused", "shop-checkout-127", end(`refused: "retry_test.go" is outside the plan`))

	p := plan("Open port 8443 of the checkout service to the partner network", "network_exposure", "deploy/service.yaml")
	h.planned("shop-checkout-128", p, .12)
	h.add(time.Second, "gate.plan", "shop-checkout-128", ports.Decision{Wait: true, Reason: "class network_exposure always needs a person", Policy: "1"})
	want := policy.Wanted{Job: "shop-checkout-128", Requester: "rosa", Editors: []string{}, Title: "Partner needs access to checkout",
		Text: "The partner calls us on port 8443 from their own network.\n\nPlease open it in the service, only for the range they gave us: 203.0.113.0/24.",
		URL:  "http://git.example.test:3000/shop/checkout/issues/128", Plan: p}
	h.add(time.Second, "approval.wanted", want.Job, want.Detail())
	h.add(time.Second, "job.waiting", want.Job, end("class network_exposure always needs a person"))

	job := "shop-checkout-129"
	h.planned(job, plan("Round the total once, not for each line", "code", "total.go", "total_test.go"), .14)
	h.add(time.Second, "gate.plan", job, yes)
	h.round(job, 0, "plan: unit tests failed", []string{"total.go"}, evidence("failed", "exit code 1", ""), .52)
	h.round(job, 1, "", []string{"total.go", "total_test.go"}, evidence("passed", "exit code 0, before the change 1", "no finding"), .37)
	clash := router.Conflict{Repo: "shop/checkout", URL: h.opened(job, 47), Head: "h1", Base: "b2", Files: []string{"total.go"}}
	h.add(time.Second, "request.state", job, afterwards.Followed{Repo: clash.Repo, URL: clash.URL, State: "open", CI: "passed", Conflict: true})
	h.add(time.Minute, "gate.start", job, yes)
	h.add(time.Second, "publish.resume", job, nil)
	h.add(time.Second, "conflict.found", job, clash)
	h.add(time.Second, "recover", job, m{"step": "conflict", "repo": clash.Repo, "try": 2, "limit": 3, "cause": "the request has a merge conflict"})
	h.add(time.Minute, "recover", job, m{"step": "conflict", "repo": clash.Repo, "try": 3, "limit": 3, "cause": "the writer left a conflict mark in total.go"})
	clash.Reason = "the writer left a conflict mark in total.go (no try is left, 3 of 3 are used)"
	h.add(time.Minute, "conflict.kept", job, clash)
	h.add(time.Second, "job.opened", job, m{"result": m{"ticket": job, "state": "opened", "requests": []string{clash.URL}, "reason": "a person has to solve the merge conflict of " + clash.URL + ": " + clash.Reason}})

	h.planned("shop-catalog-14", plan("Cache the price list for a minute", "code", "prices.go"), .09)
	h.usage("shop-catalog-14", "writer", "claude-sonnet-5-5", 2.93)
	h.add(time.Second, "gate.plan", "shop-catalog-14", yes)
	h.add(time.Second, "limit", "shop-catalog-14", m{"reason": "cost limit: this run used 3.02 of 3.00 US dollars (usd_per_run)"})
	h.add(time.Second, "job.failed", "shop-catalog-14", end("cost limit: this run used 3.02 of 3.00 US dollars (usd_per_run)"))

	h.planned("shop-catalog-13", plan("Load the pictures of a product later", "code", "pictures.go"), .09)
	h.add(time.Second, "gate.plan", "shop-catalog-13", yes)
	h.usage("shop-catalog-13", "writer", "claude-sonnet-5-5", .2)
	h.add(time.Second, "job.failed", "shop-catalog-13", end("the worker ended with exit code 137 (no try is left, 2 of 2 are used)"))

	h.planned("shop-checkout-130", plan("Send the receipt after the payment, not before", "code", "receipt.go"), .11)
	h.add(time.Second, "gate.plan", "shop-checkout-130", yes)
	h.add(time.Second, "usage", "shop-checkout-130", audit.Spend{Role: "writer", Model: "claude-sonnet-5-5", Usage: contract.Usage{USD: .34, Measured: true, Estimated: true}})
	if h.err != nil {
		return h.err
	}
	var out []byte
	for _, r := range h.recs {
		b, _ := json.Marshal(r)
		out = append(append(out, b...), '\n')
	}
	if err := os.WriteFile(file, out, 0o600); err != nil {
		return err
	}
	// The forge of the sample does not exist, so the panel shows this as the last answer.
	asked, _ := json.Marshal(map[string]afterwards.Asked{"http://git.example.test:3000/shop/checkout/pulls/47": {At: time.Now().Add(-12 * time.Minute)}})
	return os.WriteFile(filepath.Join(filepath.Dir(file), "asked.json"), asked, 0o600)
}

func init() {
	ports.Register("model_choice", "gateway", func(ports.Env) (ports.Models, error) { return nil, errors.New("this is only a sample") })
	ports.Describe("gateway", ports.Way{Title: "Through the gateway of the company", About: "A sample of a provider that somebody built in: the team pays the gateway once a month.",
		Estimated: true, Roles: []string{"planner", "writer"}, Needs: func(ports.Env) []string { return []string{"Ask the platform team for access to the gateway."} }})
}

// working shows the steps of a writer in one job, and leaves the transcripts of another one.
func working(ctx context.Context, data string) {
	silent := func(string, string, any) error { return nil }
	done, quiet := trace.Watch(ctx, data, "shop-checkout-129", 14, nil, silent)
	for i, role := range []string{"planner", "writer"} {
		trace.Begin(done, role).Keep(strings.NewReader(fmt.Sprintf(`{"type":"user","sessionId":"%d1111111-2222-4333-8444-555555555555","message":{"role":"user","content":"Round the total once"}}`, i)))
	}
	quiet()
	ctx, quiet = trace.Watch(ctx, data, "shop-checkout-130", 14, nil, silent)
	defer quiet()
	w := trace.Begin(ctx, "writer")
	steps := []string{"reads receipt.go", "searches the files", "reads payment/client.go", "says: The receipt is sent before the bank answers. I move the call behind the check of the payment.", "changes receipt.go",
		"runs go", "says: One test fails, because it expects the old order. <b>I look at it.</b>", "reads receipt_test.go", "changes receipt_test.go", "runs go"}
	for i := 0; ctx.Err() == nil; i++ {
		w.Step(steps[i%len(steps)])
		if i < 5 {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(6 * time.Second):
		}
	}
}

// live lets one more job pass the line, so that an open page moves.
func live(ctx context.Context, log *audit.Log) {
	job, p := "shop-catalog-15", plan("Show sold out products at the end", "code", "sort.go")
	u := func(role, model string, usd float64) any {
		return audit.Spend{Role: role, Model: model, Usage: contract.Usage{USD: usd, Measured: true}}
	}
	round := func(n int, refused string, e []contract.Evidence) any {
		return m{"repo": "shop/catalog", "round": n, "files": []string{"sort.go"}, "evidence": e, "refused": refused}
	}
	for _, s := range []struct {
		action string
		detail any
	}{
		{"gate.start", allow}, {"usage", u("planner", "claude-opus-5-5", .1)}, {"plan", m{"plan": p}}, {"gate.plan", ports.Decision{Allow: true, Reason: "by rule: plans of class code need no person"}},
		{"round", round(0, "plan: unit tests failed", evidence("failed", "exit code 1", ""))}, {"usage", u("writer", "claude-sonnet-5-5", .4)},
		{"round", round(1, "", evidence("passed", "exit code 0, before the change 1", "no finding"))}, {"gate.merge", merge},
		{"job.opened", m{"result": m{"requests": []string{"http://git.example.test:3000/shop/catalog/pulls/9"}}}},
	} {
		select {
		case <-ctx.Done():
			return
		case <-time.After(12 * time.Second):
		}
		log.Append("otto@example.com", s.action, job, s.detail)
	}
}
