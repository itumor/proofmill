// Package cli is the proofmill command.
package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"time"

	proofmill "github.com/sortie-ai/sortie"
	"github.com/sortie-ai/sortie/internal/agent/factoryjob"
	"github.com/sortie-ai/sortie/internal/factory/audit"
	"github.com/sortie-ai/sortie/internal/factory/config"
	"github.com/sortie-ai/sortie/internal/factory/forge"
	"github.com/sortie-ai/sortie/internal/factory/router"
	"github.com/sortie-ai/sortie/internal/factory/sandbox"
)

const usage = `usage: proofmill [flags] <command>
  doctor             check the config and every connection
  run                handle every waiting ticket once
  audit checkpoint   print the position to store outside this machine
  audit verify       check the log against --seq and --hash
flags:`

// Engine starts the orchestrator with its own arguments and returns its exit code.
type Engine func(ctx context.Context, args []string, stdout, stderr io.Writer) int

// Main runs the command and returns the exit code.
func Main(ctx context.Context, args []string, engine Engine) int {
	if err := run(ctx, args, engine); err != nil {
		fmt.Fprintln(os.Stderr, proofmill.Name+":", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, engine Engine) error {
	fs := flag.NewFlagSet(proofmill.Name, flag.ExitOnError)
	file := fs.String("config", "factory.yaml", "config file")
	role := fs.String("role", "operator", "role of the person at this terminal, until there is a login")
	data := fs.String("data", "data", "folder for the database and the audit log")
	offline := fs.Bool("offline", false, "doctor: skip the live checks")
	seq := fs.Int("seq", 0, "audit verify: record number of the checkpoint")
	hash := fs.String("hash", "", "audit verify: hash of the checkpoint")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage); fs.PrintDefaults() }
	fs.Parse(args)

	logFile := filepath.Join(*data, "audit.jsonl")

	switch fs.Arg(0) {
	case "doctor":
		return doctor(ctx, *file, *offline)
	case "run":
		c, err := config.Load(*file)
		if err != nil {
			return err
		}
		if p := c.Problems(); len(p) > 0 {
			return fmt.Errorf("the config has problems, run doctor: %s", p[0])
		}
		return jobs(ctx, c, *data, logFile, *role, engine)
	case "audit":
		switch fs.Arg(1) {
		case "checkpoint":
			log, err := audit.Open(logFile)
			if err != nil {
				return err
			}
			n, h := log.Checkpoint()
			fmt.Printf("--seq %d --hash %s\n", n, h)
			return nil
		case "verify":
			if *seq < 1 || *hash == "" {
				return fmt.Errorf("audit verify needs --seq and --hash from a stored checkpoint")
			}
			bad, problem, err := audit.Verify(logFile, *seq, *hash)
			if err != nil {
				return err
			}
			if problem != "" {
				return fmt.Errorf("record %d was %s", bad, problem)
			}
			fmt.Println("valid")
			return nil
		}
	}
	fs.Usage()
	return fmt.Errorf("unknown command")
}

// jobs hands each route to the orchestrator, one after the other.
// ponytail: one route at a time, one poll. A service that polls all routes is feature 1 and 3.
func jobs(ctx context.Context, c *config.Config, data, logFile, role string, engine Engine) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	log, err := audit.Open(logFile)
	if err != nil {
		return err
	}
	who := "local"
	if u, err := user.Current(); err == nil {
		who = "local:" + u.Username
	}
	total, bad := 0, 0
	for i, route := range c.Routes {
		r := &router.Router{Config: c, Route: route, Audit: log, Actor: who, Role: role}
		issues, err := r.Load()
		if err != nil {
			return err
		}
		code := 0
		if len(issues) > 0 {
			flow, err := workflow(c, filepath.Join(data, fmt.Sprintf("route-%d", i+1)), issues)
			if err != nil {
				return err
			}
			factoryjob.Active = r
			code = engine(ctx, []string{"--once", "--port", "0", "--log-level", "warn", flow}, os.Stderr, os.Stderr)
		}
		for _, res := range r.Results() {
			b, _ := json.Marshal(res)
			fmt.Println(string(b))
			total++
			if res.State == "failed" || res.State == "refused" {
				bad++
			}
		}
		if code == 1 {
			return fmt.Errorf("the orchestrator could not start route %d", i+1)
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d runs did not reach a request", bad, total)
	}
	return ctx.Err()
}

// workflow writes the orchestrator's own config for one route and returns its path.
func workflow(c *config.Config, dir string, issues []map[string]any) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(issues)
	if err != nil {
		return "", err
	}
	list := filepath.Join(dir, "issues.json")
	if err := os.WriteFile(list, b, 0o600); err != nil {
		return "", err
	}
	backoff := 300_000
	if c.Limit("repair_rounds") == 0 {
		backoff = 1 // the retry timer only finds that no run is left
	}
	// JSON is valid YAML, so nothing in a path can change the structure.
	front, err := json.MarshalIndent(map[string]any{
		"tracker": map[string]any{"kind": "file", "active_states": []string{"To Do"}, "terminal_states": []string{"Done"},
			"handoff_state": "Review", "handoff_evidence": "off"}, // the request itself is the evidence
		"file":        map[string]any{"path": list},
		"workspace":   map[string]any{"root": filepath.Join(dir, "workspaces")},
		"db_path":     filepath.Join(dir, "sortie.db"),
		"price_table": map[string]any{"fetch": false}, // no outside call that nobody configured
		"agent": map[string]any{"kind": "proofmill", "max_turns": 1, "max_retry_backoff_ms": backoff,
			"max_concurrent_agents": int(c.Limit("parallel")), "max_sessions": 1 + int(c.Limit("repair_rounds")),
			"max_cost_usd": c.Limit("usd_per_run"), "max_daily_cost_usd": c.Limit("usd_per_day")},
	}, "", "  ")
	if err != nil {
		return "", err
	}
	flow := filepath.Join(dir, "WORKFLOW.md")
	return flow, os.WriteFile(flow, []byte("---\n"+string(front)+"\n---\n{{ .issue.title }}\n"), 0o600)
}

func doctor(ctx context.Context, file string, offline bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c, err := config.Load(file)
	if err != nil {
		return err
	}
	for _, port := range config.Ports {
		state := "off"
		if f := c.Feature(port); f.On {
			state = "on, " + f.Name()
		} else if config.Built[port] == nil {
			state = "off, not built yet"
		}
		fmt.Printf("%-14s %s\n", port, state)
	}
	problems := c.Problems()
	if !offline {
		problems = append(problems, live(ctx, c)...)
	}
	for _, p := range problems {
		fmt.Println("PROBLEM:", p)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d problems found", len(problems))
	}
	fmt.Println("no problems found")
	return nil
}

func live(ctx context.Context, c *config.Config) []string {
	var out []string
	if err := sandbox.Ready(ctx, c.Feature("sandbox").Image); err != nil {
		out = append(out, err.Error())
	}
	for i, r := range c.Routes {
		conn := c.Connections[r.To.Connection]
		if conn.Type != "gitea" {
			continue // Problems already names it
		}
		token, err := config.Secret(conn.Token)
		if err != nil {
			out = append(out, fmt.Sprintf("Connection %s has no usable token: %v.", r.To.Connection, err))
			continue
		}
		g, err := forge.NewGitea(conn.URL, token, conn.CAFile)
		if err != nil {
			out = append(out, fmt.Sprintf("Connection %s cannot be used: %v.", r.To.Connection, err))
			continue
		}
		for _, repo := range r.To.Repos {
			if _, err := g.CanPush(ctx, repo); err != nil {
				out = append(out, fmt.Sprintf("Route %d cannot write to %s: %v.", i+1, repo, err))
			}
		}
	}
	return out
}
