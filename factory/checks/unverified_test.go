package checks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const changedA = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n package a\n \n-var x = 1\n+var x = 2\n"

// judgeFinding gives the review one answer of a reviewer and returns the evidence.
func judgeFinding(t *testing.T, unverified any, in ports.CheckIn, answer string) contract.Evidence {
	t.Helper()
	env := reviewEnv(true)
	if unverified != nil {
		env.Settings = map[string]any{"unverified": unverified}
	}
	s := &stub{answers: []string{answer}, model: "m2"}
	in.Ticket = contract.Ticket{Key: "T-1", Title: "t", Author: "a", URL: "u"}
	in.WriterModel, in.Sandbox, in.Models = "m1", s, s
	ev, _, err := review{env: env}.Check(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return ev[0]
}

func found(file, severity string) string {
	return `{"file":"` + file + `","line":3,"severity":"` + severity + `","problem":"off by one"}`
}

func answer(verdict string, findings ...string) string {
	return `{"verdict":"` + verdict + `","findings":[` + strings.Join(findings, ",") + `]}`
}

func TestUnverifiedFinding(t *testing.T) {
	in := ports.CheckIn{Patch: []byte(changedA)}
	for _, c := range []struct {
		name, answer, on, off string
		marks                 int
	}{
		{"reject", answer("reject", found("other.go", "major")), "skipped", "failed", 1},
		{"approve with a blocker", answer("approve", found("b/other.go", "blocker")), "skipped", "failed", 1},
		{"approve with a small note", answer("approve", found("other.go", "minor")), "skipped", "passed", 1},
		{"reject with a small note", answer("reject", found("other.go", "minor")), "failed", "failed", 1},
		{"serious outside, small inside", answer("reject", found("other.go", "major"), found("a.go", "minor")), "skipped", "failed", 1},
		{"small note inside", answer("approve", found("a.go", "minor")), "passed", "passed", 0},
		{"no file name", answer("reject", found(" ", "major")), "failed", "failed", 0},
		{"no finding", approve, "passed", "passed", 0},
	} {
		if e := judgeFinding(t, true, in, c.answer); e.Result != c.on || strings.Count(e.Log, "unverified") != c.marks {
			t.Errorf("%s, on: %+v", c.name, e)
		}
		without := judgeFinding(t, nil, in, c.answer)
		if without.Result != c.off || strings.Contains(without.Log+without.Summary, "unverified") {
			t.Errorf("%s, not set: %+v", c.name, without)
		}
		if e := judgeFinding(t, false, in, c.answer); e != without {
			t.Errorf("%s, off: %+v, want %+v", c.name, e, without)
		}
	}
}

func TestInDiffSeriousFails(t *testing.T) {
	in := ports.CheckIn{Patch: []byte(changedA)}
	for _, file := range []string{"a.go", "./a.go", "a/a.go", "b/a.go", "./b/a.go"} {
		if e := judgeFinding(t, true, in, answer("reject", found(file, "major"))); e.Result != "failed" || strings.Contains(e.Log, "unverified") {
			t.Errorf("%s: %+v", file, e)
		}
	}
	e := judgeFinding(t, true, in, answer("reject", found("other.go", "blocker"), found("a.go", "major")))
	if e.Result != "failed" || strings.Count(e.Log, "unverified") != 1 {
		t.Errorf("one inside and one outside: %+v", e)
	}
}

// The files come from the diff that the reviewer saw, whatever happened to them.
func TestFilesOfTheDiff(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := git(ctx, dir, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q")
	write("gone.go", "package a\n")
	write("same.go", "package a\n")
	write("old name.go", "package a // moved\n")
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	run("rm", "-q", "gone.go")
	run("mv", "old name.go", "new name.go")
	write("empty.txt", "")
	write("b/deep.go", "package b\n")
	write("ä.bin", "\x00\x01")
	write("text.txt", "diff --git a/same.go b/same.go\n")
	run("add", "-A")
	binary, err := git(ctx, dir, nil, nil, "diff", "--cached", "--binary", "-M", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]ports.CheckIn{"clone": {Clone: dir}, "patch": {Patch: binary}} {
		for _, file := range []string{"gone.go", "old name.go", "new name.go", "empty.txt", "b/deep.go", "b/b/deep.go", "ä.bin", "text.txt"} {
			if e := judgeFinding(t, true, in, answer("reject", found(file, "major"))); e.Result != "failed" {
				t.Errorf("%s, %s: %+v", name, file, e)
			}
		}
		if e := judgeFinding(t, true, in, answer("reject", found("same.go", "major"))); e.Result != "skipped" {
			t.Errorf("%s, a file that only the content names: %+v", name, e)
		}
	}
}
