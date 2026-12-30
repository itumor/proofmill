package intake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// overlapConfig reads each folder with a connection and a route of its own, into the repo acme/shop.
func overlapConfig(dirs ...string) *config.Config {
	c := &config.Config{Connections: map[string]config.Connection{"forge": {Type: "gitea", URL: "http://127.0.0.1:1"}}}
	for _, dir := range dirs {
		c.Connections[dir] = config.Connection{Type: "file", Path: dir}
		var r config.Route
		r.From.Connection, r.To.Connection, r.To.Repos = dir, "forge", []string{"acme/shop"}
		c.Routes = append(c.Routes, r)
	}
	return c
}

// runOverlap runs the registered command and returns what it prints.
func runOverlap(t *testing.T, c *config.Config, args ...string) (string, error) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := command.All["overlap"].Run(t.Context(), command.Env{Config: c}, args)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func ticketDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestOverlapListsOnlyTheSimilarPair(t *testing.T) {
	out, err := runOverlap(t, overlapConfig("testdata/overlap"))
	if want := "SHOP-1 SHOP-2  score 0.75  words: csv, export, invoices  files: billing/export.go\n"; err != nil || out != want {
		t.Errorf("got %q %v, want %q", out, err, want)
	}
}

func TestOverlapNamesATicketWithoutATitle(t *testing.T) {
	dir := ticketDir(t, map[string]string{
		"a.yaml":        "{key: A, title: Export invoices, author: ann, plan: {files: [x.go]}}",
		"b.yaml":        "{key: A, title: Export invoices, author: ann}",
		"broken.yaml":   "{key: B, title: Export invoices, author: ann, body: \"proofmill-plan: x\"}",
		"untitled.yaml": "{key: D, author: ann, plan: {files: [x.go]}}",
		"often.yaml":    "{key: E, title: Export invoices, author: ann, schedule: {every: 1s}}",
		"notes.txt":     "x", ".hidden.yaml": "x",
	})
	out, err := runOverlap(t, overlapConfig(dir))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{"no overlap found, tickets compared: 1", "b.yaml refused, not compared: ticket A exists twice",
		"broken.yaml refused", "often.yaml refused", "untitled.yaml refused, not compared: a ticket needs a title"}
	if len(lines) != len(want) {
		t.Fatalf("got %q", out)
	}
	for i := range want {
		if !strings.Contains(lines[i], want[i]) {
			t.Errorf("line %d is %q, want %q", i+1, lines[i], want[i])
		}
	}
}

func TestOverlapComparesFilesByRepo(t *testing.T) {
	dir := ticketDir(t, map[string]string{
		"a.yaml": "{key: A, title: Faster start, author: ann, plan: {files: [./main.go]}}",
		"b.yaml": "{key: B, title: Repair crash, author: ann, plan: {changes: [{repo: Acme/shop, files: [main.go]}]}}",
		"c.yaml": "{key: C, title: New colours, author: ann, plan: {changes: [{repo: acme/other, files: [main.go]}]}}",
		"d.yaml": "{key: D, title: Add login page, author: ann}",
		"e.yaml": "{key: E, title: Add logout page, author: ann}", // half is not more than half
	})
	if out, err := runOverlap(t, overlapConfig(dir)); err != nil || out != "A B  score 1.00  files: main.go\n" {
		t.Errorf("got %q %v", out, err)
	}
}

func TestOverlapAcrossFolders(t *testing.T) {
	one := ticketDir(t, map[string]string{"a.yaml": "{key: A, title: Export invoices, author: ann}"})
	two := ticketDir(t, map[string]string{"b.yaml": "{key: A, title: Export invoices, author: ann}"})
	c := overlapConfig(one, two)
	c.Connections["again"] = config.Connection{Type: "file", Path: one + "/"} // the same folder is read once
	out, err := runOverlap(t, c)
	if err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, "a.yaml)") || !strings.Contains(out, "b.yaml)") {
		t.Errorf("got %q %v", out, err)
	}
}

// The text of a ticket is data, also for the terminal.
func TestOverlapPrintsPlainText(t *testing.T) {
	text := `", author: ann, plan: {files: ["x\nFAKE LINE\e[2J.go"]}}`
	dir := ticketDir(t, map[string]string{"a.yaml": `{key: A, title: "One` + text, "b.yaml": `{key: B, title: "Two` + text})
	out, err := runOverlap(t, overlapConfig(dir))
	if err != nil || strings.Count(out, "\n") != 1 || strings.Contains(out, "\x1b") {
		t.Errorf("got %q %v", out, err)
	}
}

func TestOverlapRefusesWhatItCannotDo(t *testing.T) {
	if _, err := runOverlap(t, overlapConfig("testdata/overlap"), "--close"); err == nil {
		t.Error("an unknown word was ignored")
	}
	if _, err := runOverlap(t, overlapConfig()); err == nil {
		t.Error("a config without ticket files looks like no overlap")
	}
}
