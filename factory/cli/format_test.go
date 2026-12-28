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

// Somebody went back to the old release, worked with it, and upgrades again. The copy from the first
// time is stale by then.
func TestASecondUpgradeCopiesAgain(t *testing.T) {
	data := t.TempDir()
	work := filepath.Join(data, "route-1", "work")
	os.Mkdir(filepath.Dir(work), 0o700)
	for _, text := range []string{"first", "second"} {
		os.Remove(filepath.Join(data, "format")) // the guide moves it away
		os.WriteFile(work, []byte(text), 0o600)
		if err := upgrade(data); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(data, "backup-1", "route-1", "work")); string(b) != text {
			t.Errorf("the copy holds %q, the folder held %q", b, text)
		}
	}
}

func TestAFailedCopyStopsTheUpgrade(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	data := t.TempDir()
	secret := filepath.Join(data, "route-1", "work")
	os.Mkdir(filepath.Dir(secret), 0o700)
	os.WriteFile(secret, []byte("work"), 0o000)
	if err := upgrade(data); err == nil {
		t.Error("the upgrade goes on without a copy")
	}
	for _, name := range []string{"format", "backup-1"} {
		if _, err := os.Stat(filepath.Join(data, name)); err == nil {
			t.Error("a failed upgrade left", name)
		}
	}
	os.Chmod(secret, 0o600)
	if err := upgrade(data); err != nil {
		t.Error("the next try:", err)
	}
}
