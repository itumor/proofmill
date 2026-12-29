package router_test

import (
	"os"
	"path/filepath"
	"testing"

	_ "github.com/itumor/proofmill/factory/all"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

const text = `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: http://127.0.0.1:1, token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/b] }
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`

// A route must never fall back to our own worker when it asks for another factory.
func TestExternalEngineNeedsItsPackage(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func(old func(ports.Env, string) (ports.Sandbox, error)) { ports.NewEngine = old }(ports.NewEngine)

	route := c.Routes[0]
	if _, err := router.New(c, route, log, "test", "operator", dir); err != nil {
		t.Fatal("control: a route without an engine must work:", err)
	}
	route.Engine = "exec:./other-factory --fast"
	ports.NewEngine = nil
	if _, err := router.New(c, route, log, "test", "operator", dir); err == nil {
		t.Error("the route was accepted without an engine")
	}
	got := ""
	ports.NewEngine = func(_ ports.Env, command string) (ports.Sandbox, error) { got = command; return nil, nil }
	if _, err := router.New(c, route, log, "test", "operator", dir); err != nil || got != "./other-factory --fast" {
		t.Error(err, got)
	}
}
