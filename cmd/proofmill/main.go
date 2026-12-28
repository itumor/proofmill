package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"os/user"
	"time"

	proofmill "github.com/sortie-ai/sortie"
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

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, proofmill.Name+":", err)
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet(proofmill.Name, flag.ExitOnError)
	file := fs.String("config", "factory.yaml", "config file")
	logFile := fs.String("audit", "audit.jsonl", "audit log")
	role := fs.String("role", "operator", "role of the person at this terminal, until there is a login")
	offline := fs.Bool("offline", false, "doctor: skip the live checks")
	seq := fs.Int("seq", 0, "audit verify: record number of the checkpoint")
	hash := fs.String("hash", "", "audit verify: hash of the checkpoint")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, usage); fs.PrintDefaults() }
	fs.Parse(os.Args[1:])
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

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
		log, err := audit.Open(*logFile)
		if err != nil {
			return err
		}
		who := "local"
		if u, err := user.Current(); err == nil {
			who = "local:" + u.Username
		}
		results, err := (&router.Router{Config: c, Audit: log, Actor: who, Role: *role}).Run(ctx)
		bad := 0
		for _, r := range results {
			b, _ := json.Marshal(r)
			fmt.Println(string(b))
			if r.State == "failed" || r.State == "refused" {
				bad++
			}
		}
		if err == nil && bad > 0 {
			err = fmt.Errorf("%d of %d jobs did not reach a request", bad, len(results))
		}
		return err
	case "audit":
		switch fs.Arg(1) {
		case "checkpoint":
			log, err := audit.Open(*logFile)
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
			bad, problem, err := audit.Verify(*logFile, *seq, *hash)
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
