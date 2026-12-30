package decision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/plan/risk"
)

const valid = `{"title": "Keep one log", "status": "proposed", "context": "Two logs differ.", "decision": "Keep the audit log.",
	"alternatives": [{"option": "keep both", "why_not": "they differ again"}], "consequences": ["Old reports need a new source."], "evidence": ["docs/log.md"]}`

// check runs the command on a record in a folder of its own, against a repo that has docs/log.md.
func check(t *testing.T, record string) (string, error) {
	t.Helper()
	repo, file := t.TempDir(), filepath.Join(t.TempDir(), "record.json")
	outside := filepath.Join(filepath.Dir(file), "outside.md")
	for name, text := range map[string]string{filepath.Join(repo, "docs", "log.md"): "x", file: record, outside: "x"} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(repo, "docs", "link.md")); err != nil {
		t.Skip(err)
	}
	var out strings.Builder
	err := run(&out, []string{"check", "--repo", repo, file})
	return out.String(), err
}

func TestAProposalIsOK(t *testing.T) {
	if out, err := check(t, valid); err != nil || out != "ok\n" {
		t.Errorf("got %q %v", out, err)
	}
}

func TestWhatIsRefused(t *testing.T) {
	for why, c := range map[string]struct{ old, new, want string }{
		"accepted by itself":  {`"proposed"`, `"accepted"`, "only a person sets accepted"},
		"another status":      {`"proposed"`, `"done"`, "status"},
		"no context":          {`"Two logs differ."`, `" "`, "context"},
		"no alternative":      {`[{"option": "keep both", "why_not": "they differ again"}]`, `[]`, "alternatives"},
		"no evidence":         {`["docs/log.md"]`, `[]`, "evidence"},
		"a missing file":      {`"docs/log.md"`, `"docs/log.md", "docs/gone.md"`, "no such file: docs/gone.md"},
		"a folder":            {`"docs/log.md"`, `"docs"`, "no such file: docs"},
		"a way out":           {`"docs/log.md"`, `"../001/record.json"`, "no such file: ../001/record.json"},
		"a link out":          {`"docs/log.md"`, `"docs/link.md"`, "no such file: docs/link.md"},
		"an absolute path":    {`"docs/log.md"`, `"/etc/hosts"`, "no such file: /etc/hosts"},
		"a missing field":     {`"title": "Keep one log", `, ``, "title"},
		"an unknown field":    {`"title"`, `"by\u001b[2J": "me", "title"`, "by"},
		"a second object":     {`"evidence": ["docs/log.md"]}`, `"evidence": ["docs/log.md"]} {}`, "not one JSON object"},
		"a status twice":      {`"status": "proposed"`, `"status": "accepted", "status": "proposed"`, "status stands there twice"},
		"an option twice":     {`"option": "keep both"`, `"option": "a", "option": "keep both"`, "option stands there twice"},
		"a status in capital": {`"status": "proposed"`, `"status": "proposed", "Status": "accepted"`, "Status"},
	} {
		if !strings.Contains(valid, c.old) {
			t.Fatalf("%s: the valid record has no %s", why, c.old)
		}
		out, err := check(t, strings.Replace(valid, c.old, c.new, 1))
		if err == nil || out != "" || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("%s: got %q %v, want %q", why, out, err, c.want)
		}
	}
}

func TestTheCommandNeedsAFile(t *testing.T) {
	for _, args := range [][]string{nil, {"check"}, {"accept", "x.json"}, {"check", "a.json", "b.json"}, {"check", filepath.Join(t.TempDir(), "gone.json")}} {
		if err := run(new(strings.Builder), args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

// Every record of this repo is checked with each change. One that a person accepted is history: the files
// that it relied on may be gone by now.
func TestTheRecordsOfThisRepo(t *testing.T) {
	root := filepath.Join("..", "..")
	files, err := filepath.Glob(filepath.Join(root, "docs", "factory", "decisions", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no records found: %v", err)
	}
	for _, file := range files {
		if filepath.Ext(file) != ".json" {
			t.Errorf("%s is no record, because its name does not end in .json", file)
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := Check(b, root); err != nil && !errors.Is(err, ErrAccepted) {
			t.Errorf("%s refused: %v", file, err)
		}
	}
}

// The factory merges nothing of the class factory_policy without a person.
func TestARecordWaitsForAPerson(t *testing.T) {
	for file, want := range map[string]string{"docs/factory/decisions/a.json": "factory_policy", "docs/decisions/a.json": "factory_policy",
		"web/Docs/Decisions/A.JSON": "factory_policy", "docs/decisions/0001-use-go.md": "docs", "src/decisions/a.json": "code"} {
		if got := risk.OfFile(file); got != want {
			t.Errorf("%s has the class %s, want %s", file, got, want)
		}
	}
	gone := "diff --git a/docs/decisions/a.json b/docs/decisions/a.json\ndeleted file mode 100644\n--- a/docs/decisions/a.json\n+++ /dev/null\n@@ -1 +0,0 @@\n-{}\n"
	if got, _ := risk.OfPatch([]string{"docs/decisions/a.json"}, []byte(gone)); got != "factory_policy" {
		t.Errorf("a deleted record has the class %s", got)
	}
}
