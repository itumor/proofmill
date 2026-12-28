package mcp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
	_ "github.com/sortie-ai/sortie/factory/gates"
)

func call(t *testing.T, e command.Env, lines ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := Serve(t.Context(), e, strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func tool(name, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func TestServe(t *testing.T) {
	Add(Tool{Name: "say", Action: "start", Args: []string{"job", "text"}, Run: func(context.Context, command.Env, map[string]string) (any, error) { return "said", nil }})
	dir := t.TempDir()
	e := command.Env{Config: &config.Config{Dir: dir}, Data: filepath.Join(dir, "data"), Actor: "ann", Role: "operator"}
	os.Mkdir(e.Data, 0o700)
	file := audit.File(e.Data)
	log, err := audit.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("test", "job.opened", "acme-app-7", map[string]any{"result": map[string]any{"state": "opened"}}); err != nil {
		t.Fatal(err)
	}
	if out := call(t, e, tool("get_job", `{"job":"acme-app-7"}`)); !strings.Contains(out, `"isError":false`) {
		t.Error(out)
	}
	if out := call(t, e, tool("get_job", `{"job":"7"}`)); !strings.Contains(out, "did you mean acme-app-7") {
		t.Error("the number of a ticket gives no hint:", out)
	}

	secret := "AK" + "IAFAKEFAKEFAKE1234"
	call(t, e, tool("say", `{"job":"acme-app-7","text":"log in with `+secret+`"}`))
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) || !strings.Contains(string(b), `"say"`) {
		t.Error("the log for ever holds a secret that a client sent, or not the call")
	}
	// Each start reads the history of the policy in the same log as the factory.
	recs, err := audit.Read(file)
	if err != nil {
		t.Fatal(err)
	}
	policies := 0
	for _, r := range recs {
		if r.Action == "policy" {
			policies++
		}
	}
	if policies > 1 {
		t.Errorf("%d records say that the policy is new", policies)
	}
}
