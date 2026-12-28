package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeKeepsACopy(t *testing.T) {
	put := func(file, text string) {
		os.MkdirAll(filepath.Dir(file), 0o700)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(file string) string { b, _ := os.ReadFile(file); return string(b) }

	fresh := t.TempDir()
	put(filepath.Join(fresh, "audit.jsonl"), "one\n") // doctor or the panel may have written it
	if err := upgrade(fresh); err != nil || read(filepath.Join(fresh, "format")) != "2\n" {
		t.Error("a new folder:", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "backup-1")); err == nil {
		t.Error("a copy of nothing")
	}

	old := t.TempDir()
	put(filepath.Join(old, "route-1", "tickets", "a.json"), "work")
	put(filepath.Join(old, "audit.jsonl"), "one\n")
	put(filepath.Join(old, "backup-1.part", "junk"), "a copy that was cut off")
	for range 2 {
		if err := upgrade(old); err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(old, "audit.jsonl"), "one\ntwo\n") // later work does not reach the copy
	}
	if read(filepath.Join(old, "backup-1", "route-1", "tickets", "a.json")) != "work" || read(filepath.Join(old, "backup-1", "audit.jsonl")) != "one\n" {
		t.Error("the copy is not complete")
	}
	if _, err := os.Stat(filepath.Join(old, "backup-1", "junk")); err == nil {
		t.Error("the copy has old junk")
	}

	put(filepath.Join(old, "format"), "3\n")
	if err := upgrade(old); err == nil || !strings.Contains(err.Error(), "newer release") {
		t.Error("an old release uses the folder of a newer one:", err)
	}
}
