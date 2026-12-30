package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/fulldisk"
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
	for _, name := range []string{"format", "backup-1", "backup-1.part"} { // half a copy keeps a full disk full
		if _, err := os.Stat(filepath.Join(data, name)); err == nil {
			t.Error("a failed upgrade left", name)
		}
	}
	os.Chmod(secret, 0o600)
	if err := upgrade(data); err != nil {
		t.Error("the next try:", err)
	}
}

// After an upgrade or a way back the guide asks doctor whether all is well.
func TestDoctorLooksAtTheDataFolder(t *testing.T) {
	c := &config.Config{}
	for what, files := range map[string]map[string]string{
		"good":            {"format": "2\n"},
		"half a record":   {"format": "2\n", "audit.jsonl": `{"seq":1,"ti`},
		"a newer release": {"format": "3\n"},
		"junk":            {"format": "abc"},
		"a broken log":    {"format": "2\n", "audit.jsonl": "junk\n"},
	} {
		data := t.TempDir()
		for name, text := range files {
			os.WriteFile(filepath.Join(data, name), []byte(text), 0o600)
		}
		before := len(c.Problems())
		err := doctor(t.Context(), c, data, true)
		found := err != nil && !strings.HasPrefix(err.Error(), strconv.Itoa(before)+" ")
		if bad := what != "good" && what != "half a record"; found != bad {
			t.Errorf("%s: %v", what, err)
		}
		if list, _ := os.ReadDir(data); len(list) != len(files) {
			t.Errorf("%s: doctor changed the folder", what)
		}
	}
}

// A run that was killed cannot remove its copies of the repos, so the next one does.
func TestTheNextRunRemovesTheCopies(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	data, outside := t.TempDir(), os.TempDir()
	if _, err := scratch(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.MkdirTemp("", "proofmill-job-"); err != nil { // and now the kill
		t.Fatal(err)
	}
	os.Setenv("TMPDIR", outside)
	gone, err := scratch(data)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := os.ReadDir(outside); len(list) != 1 || filepath.Join(outside, list[0].Name()) != os.TempDir() {
		t.Error("left behind:", list)
	}
	gone()
	if list, _ := os.ReadDir(outside); len(list) != 0 || os.TempDir() != outside {
		t.Error("a run that ended left", list)
	}
	other := t.TempDir()
	os.WriteFile(filepath.Join(data, "scratch"), []byte(other), 0o600)
	if gone, err = scratch(data); err != nil {
		t.Fatal(err)
	}
	gone()
	if _, err := os.Stat(other); err != nil {
		t.Error("it removed a folder that no run made")
	}
}

// "no problems found" sounded as if the model servers had answered.
func TestDoctorSaysWhatItDidNotAsk(t *testing.T) {
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	doctor(t.Context(), &config.Config{Models: map[string]config.Model{"writer": {}}}, t.TempDir(), true)
	os.Stdout = was
	if b, _ := os.ReadFile(out.Name()); !strings.Contains(string(b), "note: no model server was called") {
		t.Errorf("%s", b)
	}
}

// A start on a full disk must not break the folder, or no later start would work either.
func TestAFullDiskLeavesTheLayout(t *testing.T) {
	if !fulldisk.Alone(t) {
		return
	}
	data := t.TempDir()
	if err := upgrade(data); err != nil {
		t.Fatal(err)
	}
	fulldisk.During(t, 0, func() { upgrade(data) })
	if err := upgrade(data); err != nil {
		t.Error("the data folder cannot be used any more:", err)
	}
}
