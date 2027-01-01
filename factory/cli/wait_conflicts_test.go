package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

func TestAgainStartsOneTicket(t *testing.T) {
	file, data := configured(t, strings.Replace(sound, "pack: [go]", "pack: [go]\n    resolve_conflicts: true\n    wait_with_conflicts: true", 1)), t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	add := func(action string, detail any) {
		t.Helper()
		if _, err := log.Append("x", action, "T-1", detail); err != nil {
			t.Fatal(err)
		}
	}
	const url = "https://forge.example/a/two/pulls/1"
	add("gate.start", ports.Decision{Allow: true})
	add("job.opened", map[string]any{"result": map[string]any{"requests": []string{url}}})
	add("request.state", map[string]any{"repo": "a/two", "url": url, "state": "open", "conflict": true})
	runs := 0
	engine := func(context.Context, []string, io.Writer, io.Writer) int { runs++; return 0 }
	again := func(args ...string) error {
		return run(context.Background(), append([]string{"--config", file, "--data", data, "again"}, args...), engine)
	}
	asked := func() (n int) {
		recs, err := audit.Read(audit.File(data))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.Action == "conflict.asked" && r.Job == "T-1" {
				n++
			}
		}
		return n
	}
	if err := again("T-1"); err != nil || asked() != 0 || runs != 0 {
		t.Errorf("without a noted conflict: %v, %d decisions, %d runs", err, asked(), runs)
	}
	note := router.Conflict{Repo: "a/two", URL: url, Head: "h1", Base: "b1", Files: []string{"x"}}
	add("conflict.waits", note)
	for _, c := range []struct {
		says string
		args []string
	}{{"refused: ", []string{"T-1", "--role", "viewer"}}, {"refused: ", []string{"--role", "viewer", "T-1"}}, {"needs the key", nil}, {"does not know", []string{"T-1", "T-2"}}, {"no record", []string{"T-2"}}} {
		if err := again(c.args...); err == nil || !strings.Contains(err.Error(), c.says) || asked() != 0 || runs != 0 {
			t.Errorf("%q: %v, %d decisions, %d runs", c.args, err, asked(), runs)
		}
	}
	if err := control.Halt(log, data, "otto", false); err != nil {
		t.Fatal(err)
	}
	if err := again("T-1"); err == nil || asked() != 0 || control.Stopped(data) == nil {
		t.Error("it started a stopped factory:", err)
	}
	if err := control.Release(log, data, "otto"); err != nil {
		t.Fatal(err)
	}
	if err := again("T-1"); err != nil || asked() != 1 || runs != 1 {
		t.Errorf("%v, %d decisions, %d runs", err, asked(), runs)
	}
	if err := again("T-1"); err != nil || asked() != 1 || runs != 1 {
		t.Errorf("the second start: %v, %d decisions, %d runs", err, asked(), runs)
	}

	note.Base = "b2"
	add("conflict.waits", note)
	k, err := control.Keep(data, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if err := again("T-1"); err != nil || asked() != 2 || runs != 1 {
		t.Errorf("with a running factory: %v, %d decisions, %d runs", err, asked(), runs)
	}
}

// The gate says who merges, and the router leaves no conflict to a person when a machine may merge.
func TestTheGateSaysWhoMerges(t *testing.T) {
	change := func(file string) []byte {
		return []byte("diff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file + "\n@@ -1 +1 @@\n-one\n+two\n")
	}
	for name, c := range map[string]struct {
		level, class, file string
		person             bool
	}{
		"a person merges everything":   {"propose", "code", "x.go", true},
		"only a shadow":                {"shadow", "code", "x.go", true},
		"merged on trust":              {"auto", "code", "x.go", false},
		"merged at once":               {"auto_now", "code", "x.go", false},
		"a protected plan":             {"auto_now", "factory_policy", "x.go", true},
		"a protected file in the code": {"auto_now", "code", "factory/gates/gates.go", true},
	} {
		cfg, err := config.Load(configured(t, strings.Replace(sound, "pack: [go]", "pack: [go]\n    autonomy: "+c.level, 1)))
		if err != nil {
			t.Fatal(err)
		}
		data := t.TempDir()
		log, err := audit.Open(audit.File(data))
		if err != nil {
			t.Fatal(err)
		}
		g, _, err := ports.One[ports.Gates](ports.Env{Config: cfg, Route: cfg.Routes[0], Data: data + "/route", Record: func(action, job string, detail any) error {
			_, err := log.Append("x", action, job, detail)
			return err
		}}, "gates")
		if err != nil {
			t.Fatal(err)
		}
		d, err := g.Opened(t.Context(), ports.Opened{Job: "T-1", Repo: "a/two", Class: c.class, Level: cfg.Routes[0].Level(c.class, cfg.Protected()), Patch: change(c.file),
			Evidence: []contract.Evidence{{Name: "c", Result: "passed"}}})
		if err != nil || d.Person != c.person {
			t.Errorf("%s: %+v, %v", name, d, err)
		}
	}
}
