// Command uidemo shows the web panel with sample jobs, or with the log of a real factory. It has its
// own login provider that logs in the person named with --as without a password, so it listens on
// this machine only and is no way to run the panel for others.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/itumor/proofmill/e2e/govern/op"
	_ "github.com/itumor/proofmill/factory/all" // the forms offer what the program can do
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/web"
)

const setup = `version: 1
connections:
  forge: { type: gitea, url: "http://git.example.test:3000", token: "env:PROOFMILL_DEMO_TOKEN" }
routes:
  - name: Shop
    from: { connection: forge, labels: [proofmill] }
    to: { connection: forge, repos: [shop/checkout, shop/catalog] }
    pack: [go]
    autonomy: { default: propose, docs: auto, code: shadow }
features:
  intake: { on: true }
  plan: { on: true }
  model_choice: { on: true }
  request: { on: true }
  tests: { on: true }
  review_agent: { on: true }
  after_merge: { on: true }
  gates: { on: true, policy: policy.yaml }
models:
  planner: { harness: opencode, provider: anthropic, model: claude-opus-5-5, key: "env:PROOFMILL_DEMO_KEY" }
  writer: { harness: opencode, provider: anthropic, model: claude-sonnet-5-5, key: "env:PROOFMILL_DEMO_KEY" }
  reviewer: { harness: opencode, provider: anthropic, model: claude-opus-5-5, key: "env:PROOFMILL_DEMO_KEY" }
limits: { usd_per_run: 3, usd_per_day: 20 }
`

const people = `
plan_approval: [network_exposure, identity_access, secrets, production_database, data_deletion]
people:
  - { id: vera@example.com, role: viewer }
  - { id: otto@example.com, role: operator }
  - { id: paula@example.com, role: approver }
  - { id: rosa@example.com, role: operator, also: [rosa] }
  - { id: ada@example.com, role: admin }
`

func main() {
	listen := flag.String("listen", "127.0.0.1:8470", "address on this machine")
	as := flag.String("as", "paula@example.com", "who logs in: vera (viewer), otto (operator) or paula (approver) or ada (admin, who may change the setup), each @example.com")
	from := flag.String("log", "", "show a copy of this audit.jsonl instead of sample jobs")
	password := flag.Bool("password", false, "show the login with a user name and a password; the terminal prints the password")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *listen, *as, *from, *password); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "uidemo:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, listen, as, from string, password bool) error {
	if host, _, err := net.SplitHostPort(listen); err != nil || !policy.Loopback(host) {
		return fmt.Errorf("--listen must be an address of this machine only")
	}
	dir, err := os.MkdirTemp("", "proofmill-ui")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	login := op.New()
	defer login.Close()
	login.As(as, nil, nil)
	write := func(name, text string) error { return os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600) }
	server := "login: { issuer: '" + login.URL + "', client_id: " + op.Client + " }\n"
	if password {
		server = ""
	}
	if err := write("policy.yaml", "version: 1\n"+server+people); err != nil {
		return err
	}
	if err := write("factory.yaml", setup); err != nil {
		return err
	}
	settings := filepath.Join(dir, "factory.yaml")
	load := func() (*config.Config, error) { return config.Load(settings, config.ChangesFile(dir)) }
	c, err := load()
	if err != nil {
		return err
	}
	file := audit.File(dir)
	if from != "" {
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		if err := os.WriteFile(file, b, 0o600); err != nil {
			return err
		}
	}
	if from == "" {
		if err := sample(file, c); err != nil {
			return err
		}
		log, err := audit.Open(file)
		if err != nil {
			return err
		}
		go live(ctx, log)
		go working(ctx, dir)
	}
	web.Start = func(context.Context, string, string) error {
		return errors.New("there is no factory behind this sample")
	}
	return command.All["panel"].Run(ctx, command.Env{Config: c, Data: dir, File: settings, Load: load}, []string{"--listen", listen, "--every", "1h"})
}
