// Command sample writes a factory with invented jobs in every state, so that somebody who works on
// the look of the panel sees all of it without a real factory:
//
//	go run ./factory/web/sample /tmp/sample
//	go build -o /tmp/proofmill ./cmd/sortie
//	/tmp/proofmill --config /tmp/sample/factory.yaml --data /tmp/sample/data panel --local
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/quota"
)

const settings = `# Invented settings for the look of the panel. No server of this file exists.
version: 1
connections:
  code: { type: gitea, url: "https://git.shop.example", token: "env:PROOFMILL_SAMPLE_TOKEN" }
routes:
  - name: Shop
    from: { connection: code, labels: [factory] }
    to: { connection: code, repos: [shop/web] }
    autonomy: auto_now
    auto_mode: true
    recover: 5
  - name: Payments
    from: { connection: code, labels: [factory] }
    to: { connection: code, repos: [shop/payments] }
    autonomy: propose
models:
  planner: { harness: claude-code, provider: anthropic, model: claude-opus-5-6 }
  writer: { harness: claude-code, provider: anthropic, model: claude-opus-5-6 }
  reviewer: { harness: claude-code, provider: anthropic, model: claude-sonnet-5-6 }
limits: { parallel: 6, open_requests: 20, repair_rounds: 5, usd_per_run: 40, usd_per_day: 25 }
`

type record struct {
	ago         time.Duration
	action, job string
	detail      any
}

type obj = map[string]any

var recs []record

// job tells the story of one ticket: each call goes on some minutes after the one before.
type job struct {
	key, title, repo, class string
	number                  int
	ago                     time.Duration
}

func (j *job) add(after time.Duration, action string, detail any) *job {
	j.ago -= after
	recs = append(recs, record{j.ago, action, j.key, detail})
	return j
}

func (j *job) url() string {
	return fmt.Sprintf("https://git.shop.example/%s/pulls/%d", j.repo, j.number)
}

func (j *job) commit() string { return fmt.Sprintf("%040x", j.number*7919) }

func (j *job) spend(role string, usd float64) *job {
	model := "claude-opus-5-6"
	if role == "reviewer" {
		model = "claude-sonnet-5-6"
	}
	in := int64(usd * 210_000)
	return j.add(time.Minute, "usage", obj{"role": role, "model": model, "project": "Shop",
		"usage": contract.Usage{InputTokens: in, OutputTokens: in / 40, USD: usd, Measured: true}})
}

func (j *job) plan() contract.Plan {
	return contract.Plan{Scope: j.title + ".", RiskClass: j.class,
		Changes:          []contract.Change{{Repo: j.repo, Files: []string{"src/cart/total.ts", "src/cart/total.test.ts", "docs/cart.md"}}},
		AcceptanceChecks: []contract.Check{{Name: "the new behaviour works", Command: "npm test -- cart"}, {Name: "the old carts still load", Command: "npm test -- migration"}},
		ExpectedResult:   "A customer sees the right total before the payment."}
}

func start(key, title, repo, class string, number int, ago time.Duration) *job {
	j := &job{key, title, repo, class, number, ago}
	j.add(0, "ticket.origin", obj{"server": "https://git.shop.example", "people": []string{"mara"}})
	return j.add(time.Minute, "gate.start", ports.Decision{Allow: true, Reason: "role operator may start", Policy: "builtin-1"})
}

func (j *job) planned() *job {
	j.spend("planner", 0.62)
	j.add(time.Minute, "plan", obj{"plan": j.plan(), "ticket": contract.Ticket{Key: j.key, Title: j.title, Body: "Customers told us about this twice.",
		Author: "mara", URL: fmt.Sprintf("https://git.shop.example/%s/issues/%d", j.repo, j.number)}})
	return j
}

func (j *job) allowed() *job {
	return j.planned().add(time.Minute, "gate.plan", ports.Decision{Allow: true, Reason: "approved automatically: the policy sends no plan of class code to a person", Policy: "builtin-1"})
}

func (j *job) round(n int, refused string) *job {
	j.spend("writer", 1.35).spend("reviewer", 0.21)
	list := []contract.Evidence{{Name: "patch", Result: "passed", Summary: "3 files in scope, no secret found, within size limits"},
		{Name: "plan: the new behaviour works", Result: "passed", Summary: "exit code 0, before the change 1", Log: "PASS  src/cart/total.test.ts\n  adds the shipping cost\n  rounds to cents"},
		{Name: "node: tests", Result: "passed", Summary: "212 tests passed, before the change 209"},
		{Name: "review", Result: "passed", Summary: "claude-sonnet-5-6: approve, 0 findings"}}
	if refused != "" {
		list[2] = contract.Evidence{Name: "node: tests", Result: "failed", Summary: "1 of 212 tests failed", Log: "FAIL  src/cart/total.test.ts\n  Expected: 12.90\n  Received: 12.9"}
		list = list[:3]
	}
	return j.add(6*time.Minute, "round", obj{"repo": j.repo, "round": n, "files": j.plan().Changes[0].Files, "evidence": list, "refused": refused})
}

func (j *job) again(step, cause string, try int) *job {
	return j.add(time.Minute, "recover", obj{"cause": cause, "limit": 5, "repo": j.repo, "step": step, "try": try})
}

func (j *job) end(action, state, reason string, open bool) *job {
	r := obj{"ticket": j.key, "state": state, "reason": reason}
	if open {
		r["requests"] = []string{j.url()}
	}
	return j.add(time.Minute, action, obj{"result": r})
}

func (j *job) opened() *job {
	return j.add(8*time.Minute, "ci", obj{"ci": "passed", "head": j.commit(), "repo": j.repo}).end("job.opened", "opened", "", true)
}

func (j *job) merged() *job {
	id := fmt.Sprint(j.number)
	j.add(0, "autonomy.opened", obj{"repo": j.repo, "id": id, "class": j.class, "level": "auto_now", "green": true, "head": j.commit()})
	j.add(3*time.Minute, "autonomy.merging", obj{"repo": j.repo, "id": id, "head": j.commit(), "reasons": []string{"every check of the factory passed", "a second model reviewed it"}})
	j.add(time.Minute, "autonomy.outcome", obj{"repo": j.repo, "id": id, "merged": true, "head": j.commit()})
	j.add(0, "request.state", obj{"repo": j.repo, "url": j.url(), "state": "merged", "merged_at": time.Now().Add(-j.ago).UTC().Format(time.RFC3339)})
	return j.add(time.Minute, "ticket.closed", obj{"requests": []string{j.url()}})
}

func (j *job) after(state, reason string) *job {
	return j.add(9*time.Minute, "after."+state, obj{"job": j.key, "repo": j.repo, "state": state, "reason": reason, "commit": j.commit(),
		"link": "https://git.shop.example/" + j.repo + "/commit/" + j.commit()})
}

func story() {
	const h = time.Hour
	old := []string{"Show the delivery date in the cart", "Remember the last address", "Faster search in the catalogue", "Sort reviews by date",
		"Fix the broken link in the footer", "Translate the order e-mail", "Show a hint when the voucher ran out", "Load pictures only when they are visible",
		"Let customers cancel within an hour", "Correct the tax for Norway", "Keep the filter after going back", "Shorter names in the invoice"}
	for i, title := range old {
		j := start(fmt.Sprintf("SHOP-%d", 101+i), title, "shop/web", "code", 301+i, time.Duration(13-i)*24*h+5*h).allowed()
		for n := range i % 3 {
			j.round(n, "refused: check \"node: tests\" failed").again("checks", "refused: check \"node: tests\" failed", n+1)
		}
		j.round(i%3, "").opened().merged().after("healthy", "the checks pass on the target branch")
	}
	start("SHOP-115", "Move the old orders to the new table", "shop/web", "production_database", 315, 9*h).planned().
		add(time.Minute, "gate.plan", ports.Decision{Wait: true, Reason: "a plan of class production_database waits for a person", Policy: "builtin-1"}).
		end("job.refused", "refused", "refused: a rollback of the table is missing in the plan", false)
	start("SHOP-116", "Show the shipping cost before the payment", "shop/web", "code", 316, 7*h).allowed().round(0, "").opened().merged().
		after("broken", "the checks of the merged commit failed on the target branch")
	start("SHOP-117", "Let the support team see returned orders", "shop/web", "identity_access", 317, 5*h).allowed().round(0, "").opened().
		add(0, "gate.merge", ports.Decision{Reason: "class identity_access always waits for a person", Policy: "builtin-1"})
	j := start("SHOP-118", "Delete carts that are older than a year", "shop/payments", "data_deletion", 318, 3*h).planned()
	want := policy.Want(contract.Ticket{Key: j.key, Title: j.title, Body: "Old carts make the nightly job slow. Please remove carts that nobody touched for a year.",
		Author: "mara", URL: "https://git.shop.example/shop/payments/issues/318"}, j.plan())
	j.add(0, "gate.plan", ports.Decision{Wait: true, Reason: "a plan of class data_deletion waits for a person", Policy: "builtin-1"}).
		add(0, "approval.wanted", want.Detail()).end("job.waiting", "waiting", "a plan of class data_deletion waits for a person", false)
	start("SHOP-119", "Print the invoice in the language of the customer", "shop/web", "code", 319, 2*h).allowed().round(0, "").opened().
		add(5*time.Minute, "conflict.found", obj{"repo": "shop/web", "url": "https://git.shop.example/shop/web/pulls/319", "files": []string{"src/invoice/print.ts"}})
	start("SHOP-120", "Round every price the same way", "shop/web", "code", 320, 50*time.Minute).allowed().
		round(0, "refused: check \"node: tests\" failed").again("checks", "refused: check \"node: tests\" failed", 1)
	start("SHOP-121", "Offer the pick-up in the shop", "shop/web", "code", 321, 14*time.Minute).allowed()
	start("SHOP-122", "Warn before the session ends", "shop/web", "code", 322, 3*time.Minute)
}

// write makes the log as the factory does: every record holds the hash of the one before.
func write(path string) error {
	sort.SliceStable(recs, func(a, b int) bool { return recs[a].ago > recs[b].ago })
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	prev, now := "", time.Now().UTC()
	for i, r := range recs {
		detail, err := json.Marshal(r.detail)
		if err != nil {
			return err
		}
		rec := audit.Record{Seq: i + 1, Prev: prev, At: now.Add(-r.ago).Format(time.RFC3339Nano), Actor: "mara", Action: r.action, Job: r.job, Detail: detail}
		b, _ := json.Marshal(rec)
		sum := sha256.Sum256(b)
		rec.Hash = hex.EncodeToString(sum[:])
		prev = rec.Hash
		if err := json.NewEncoder(f).Encode(rec); err != nil {
			return err
		}
	}
	return nil
}

func run(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(settings), 0o600); err != nil {
		return err
	}
	story()
	now := time.Now()
	for _, l := range []quota.Limit{
		{Provider: quota.Claude, Window: quota.FiveHours, Used: new(0.86), Reset: now.Add(100 * time.Minute), Seen: now.Add(-4 * time.Minute)},
		{Provider: quota.Claude, Window: quota.Week, Used: new(0.41), Reset: now.Add(76 * time.Hour), Seen: now.Add(-4 * time.Minute)},
		{Provider: quota.Claude, Window: "week, Opus", Used: new(0.93), Reset: now.Add(-2 * time.Hour), Seen: now.Add(-30 * time.Hour)},
		{Provider: quota.Model("anthropic", "claude-opus-5-6"), Window: "input tokens", Key: true, Used: new(0.12), Reset: now.Add(-3 * time.Minute), Seen: now.Add(-4 * time.Minute)},
		{Provider: quota.Model("anthropic", "claude-opus-5-6"), Window: "requests", Key: true, Used: new(0.02), Reset: now.Add(-3 * time.Minute), Seen: now.Add(-4 * time.Minute)},
	} {
		if err := quota.Save(filepath.Join(dir, "data"), l); err != nil {
			return err
		}
	}
	return write(audit.File(filepath.Join(dir, "data")))
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./factory/web/sample <new folder>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
