package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	_ "github.com/itumor/proofmill/internal/scm/gitea"
)

const twoProjects = `version: 1
connections:
  good: { type: gitea, url: "%[1]s", token: "env:PROOFMILL_TEST_GOOD" }
  bad: { type: gitea, url: "%[1]s", token: "env:PROOFMILL_TEST_BAD" }
routes:
  - from: { connection: good, labels: [factory] }
    to: { connection: good, repos: [team/one] }
    pack: [go]
  - from: { connection: bad, labels: [factory] }
    to: { connection: bad, repos: [team/two] }
    pack: [%[2]s]
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`

// project makes a factory with two projects on one Gitea, which knows only the token of the first.
// It repeats a wrong one, as some servers do.
func project(t *testing.T, pack string, wrong http.HandlerFunc) (c *config.Config, good, bad string) {
	t.Helper()
	good, bad = "good-"+"not-a-real-value/1", "bad-"+"not-a-real-value/2"
	t.Setenv("PROOFMILL_TEST_GOOD", good)
	t.Setenv("PROOFMILL_TEST_BAD", bad)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\necho 29.0.0\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("the check changes something:", r.Method, r.URL)
		}
		switch {
		case r.Header.Get("Authorization") != "token "+good:
			wrong(w, r)
		case strings.HasSuffix(r.URL.Path, "/labels"):
			fmt.Fprint(w, `[{"id":1,"name":"factory"},{"id":2,"name":"done"}]`)
		case strings.HasSuffix(r.URL.Path, "/issues"):
			fmt.Fprint(w, `[]`)
		default:
			fmt.Fprint(w, `{"default_branch":"main","permissions":{"push":true}}`)
		}
	}))
	t.Cleanup(s.Close)
	file := filepath.Join(dir, "factory.yaml")
	os.WriteFile(file, fmt.Appendf(nil, twoProjects, s.URL, pack), 0o600)
	return loaded(t, file), good, bad
}

func TestProblemsOfOneProject(t *testing.T) {
	c, _, bad := project(t, "go", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "token ")
		body := fmt.Sprintf(`{"message":"no user for %s"}`, token)
		conn, _, err := w.(http.Hijacker).Hijack() // the clients keep the words of the status line as they are
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "HTTP/1.1 401 no user for %s, %s, %s, %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			token, url.QueryEscape(token), base64.StdEncoding.EncodeToString([]byte(token)), token[:12], len(body), body)
	})
	check := func(only ...int) []string { return problems(t.Context(), c, t.TempDir(), false, only...) }
	if got := check(0); len(got) > 0 {
		t.Errorf("a healthy project: %q", got)
	}
	one := check(1)
	text := strings.Join(one, "\n")
	if !strings.Contains(text, "Route 2 cannot read tickets from bad: ") || !strings.Contains(text, "Route 2 cannot write to team/two: ") || strings.Contains(text, "Route 1") {
		t.Errorf("a wrong token: %q", one)
	}
	if !strings.Contains(text, "[token]") {
		t.Errorf("control, the server did not repeat the token: %q", one)
	}
	for _, s := range []string{bad, bad[:9], url.QueryEscape(bad), base64.StdEncoding.EncodeToString([]byte(bad))[:12]} {
		if strings.Contains(text, s) {
			t.Errorf("%q is in the problems: %q", s, one)
		}
	}
	if all := strings.Join(check(), "\n"); all != text { // the doctor command
		t.Errorf("all projects: %q, only the second: %q", all, text)
	}
}

// What another project does wrong must not hide the state of this one, and must not stand here.
func TestAnotherProjectIsBroken(t *testing.T) {
	c, _, _ := project(t, "no-such-pack", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	c.Routes[1].Engine = "strange"
	if got := problems(t.Context(), c, t.TempDir(), false, 0); len(got) > 0 {
		t.Errorf("the first: %q", got)
	}
	got := strings.Join(problems(t.Context(), c, t.TempDir(), false, 1), "\n")
	if !strings.Contains(got, "Route 2 has a pack that cannot be used") || !strings.Contains(got, "Route 2 uses an external engine") {
		t.Errorf("the second: %q", got)
	}
}

func TestASilentServerDoesNotHoldTheCheck(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	end := make(chan bool)
	c, _, _ := project(t, "go", func(http.ResponseWriter, *http.Request) {
		stop() // the time is over while the server has the question
		<-end
	})
	t.Cleanup(func() { close(end) }) // before the server closes
	got := strings.Join(problems(ctx, c, t.TempDir(), false, 1), "\n")
	if !strings.Contains(got, "Route 2 cannot read tickets from bad: context canceled") {
		t.Errorf("%q", got)
	}
}

func TestWithoutSecrets(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_JIRA", "ada@example.com:"+"not-a-real-key")
	known := sent(config.Connection{URL: "https://u:" + "not-a-real-word" + "@git.example.com", Token: "env:PROOFMILL_TEST_JIRA"})
	for text, want := range map[string]string{
		"key not-a-real-key.":                   "key [token].",
		"cut not-a-rea":                         "cut [token]",
		"word not-a-real-word.":                 "word [token].",
		"401 for repo a/b":                      "401 for repo a/b",
		"found ghp_" + strings.Repeat("a1", 20): "A problem is not shown, because its text contains a GitHub token.",
	} {
		if got := withoutSecrets(text, known); got != want {
			t.Errorf("%q: %q, not %q", text, got, want)
		}
	}
}

// The panel checks one project while a run of another one reads its workflow again.
func TestEachConnectionKeepsItsToken(t *testing.T) {
	c, good, bad := project(t, "go", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[{"name":"factory"}]`) })
	key := func(i int) string {
		in, _, err := ports.One[ports.Intake](ports.Env{Config: c, Route: c.Routes[i], Data: t.TempDir()}, "intake")
		if err != nil {
			t.Fatal(err)
		}
		flow, err := in.Workflow(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return flow["tracker"].(map[string]any)["api_key"].(string)
	}
	first, second := key(0), key(1)
	if a, b := os.ExpandEnv(first), os.ExpandEnv(second); a != good || b != bad {
		t.Errorf("the first has its own token: %v, the second: %v", a == good, b == bad)
	}
}

// The check only reads: it works while the factory is stopped and while another process keeps it
// running, and leaves the order, the state of that process, the log and everything else as they are.
func TestTheCheckOnlyReads(t *testing.T) {
	c, _, _ := project(t, "go", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	k, err := control.Keep(data, "ada")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k.Close() })
	if err := control.Halt(log, data, "ada", true); err != nil {
		t.Fatal(err)
	}
	state := func() map[string]string {
		all := map[string]string{}
		filepath.WalkDir(data, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				t.Error(err)
			} else if !d.IsDir() {
				b, _ := os.ReadFile(path)
				all[path] = string(b)
			} else {
				all[path] = ""
			}
			return nil
		})
		return all
	}
	before := state()
	if got := problems(t.Context(), c, data, false, 0); len(got) > 0 {
		t.Errorf("%q", got)
	}
	if after := state(); !maps.Equal(before, after) {
		t.Errorf("before: %v, after: %v", before, after)
	}
	if control.Stopped(data) == nil || control.Watching(data) == nil {
		t.Error("the factory is not stopped or not kept any more")
	}
}
