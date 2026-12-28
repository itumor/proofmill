package learn

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// talk sends one line for each message and returns the answers by id.
func (j *job) talk(t *testing.T, role string, messages ...string) map[string]string {
	t.Helper()
	c, cancel := j.cmd("--role", role, "mcp")
	defer cancel()
	c.Stdin = strings.NewReader(strings.Join(messages, "\n") + "\n")
	var errs bytes.Buffer
	c.Stderr = &errs
	out, err := c.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, errs.String())
	}
	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var m struct{ ID json.RawMessage }
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("no JSON on standard output: %q", l)
		}
		got[string(m.ID)] = l
	}
	return got
}

func callTool(id, name, args string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func TestMCPGivesNoMoreThanTheRole(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "mcp", app)
	j := newJob(t, []string{repo}, ticket, fix, "", "")
	s.merge(t, repo, opened(t, j, repo), "merge")
	hello := []string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
	}
	list := callTool("2", "list_jobs", `{}`)
	undo := callTool("3", "undo_job", `{"job":"T-1"}`)

	// A viewer reads and cannot start anything.
	got := j.talk(t, "viewer", append(hello, list, undo)...)
	if !strings.Contains(got["0"], `"protocolVersion":"2025-06-18"`) || !strings.Contains(got["1"], "list_jobs") || strings.Contains(got["1"], "undo_job") {
		t.Errorf("%v", got)
	}
	if !strings.Contains(got["2"], "T-1") || !strings.Contains(got["2"], `"isError":false`) {
		t.Error(got["2"])
	}
	if !strings.Contains(got["3"], "role viewer may not start") || !strings.Contains(got["3"], `"isError":true`) || len(s.pulls(t, repo)) != 1 {
		t.Error(got["3"])
	}
	// An approver may not start either, and no role finds a tool to approve or merge.
	for _, role := range []string{"approver", "admin", "operator", "viewer"} {
		got := j.talk(t, role, append(hello,
			callTool("4", "approve", `{"job":"T-1"}`), callTool("5", "merge", `{"job":"T-1"}`), callTool("6", "approve_job", `{"job":"T-1"}`),
			callTool("7", "list_jobs", `{"role":"admin"}`), callTool("8", "get_job", `{}`),
			`{"jsonrpc":"2.0","id":9,"method":"tools/approve"}`, `no json`,
			`{"jsonrpc":"2.0","id":10,"method":"ping","x":"`+strings.Repeat("x", 5<<20)+`"}`, `{"jsonrpc":"2.0","id":11,"method":"ping"}`)...)
		if !strings.Contains(got["11"], `"result"`) {
			t.Errorf("a message that is too long stops the server: %s", got["11"])
		}
		for _, word := range []string{"approve", "merge_", "configure"} {
			if strings.Contains(strings.ReplaceAll(got["1"], "merged", ""), `"name":"`+word) {
				t.Errorf("%s is offered %s", role, word)
			}
		}
		for _, id := range []string{"4", "5", "6", "7", "8", "9", "null"} {
			if !strings.Contains(got[id], `"error"`) {
				t.Errorf("%s, message %s: %s", role, id, got[id])
			}
		}
	}
	if got := j.talk(t, "approver", undo); !strings.Contains(got["3"], "may not start") || len(s.pulls(t, repo)) != 1 {
		t.Error(got["3"])
	}
	// Control: the same call works with the right role, and the log names the tool.
	if got := j.talk(t, "operator", undo); !strings.Contains(got["3"], `"isError":false`) || len(s.pulls(t, repo)) != 2 {
		t.Error(got["3"])
	}
	log := readFile(t, j.dir+"/data/audit.jsonl")
	if strings.Count(log, `"action":"mcp.call"`) != 4 {
		t.Errorf("%d calls recorded, want 4", strings.Count(log, `"action":"mcp.call"`))
	}
}
