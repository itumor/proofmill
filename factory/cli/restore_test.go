package cli

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

const (
	ticketFile = "route-shop/tickets/T-1-abc.json"
	boxFile    = "route-shop/tickets/T-1-abc.json.outbox/job.json"
)

// saved makes a backup with a valid audit log and a data folder in which only requests.json is newer.
func saved(t *testing.T) (backup, data string) {
	t.Helper()
	t.Chdir(t.TempDir()) // no factory.yaml here
	backup, data = t.TempDir(), t.TempDir()
	log, err := audit.Open(audit.File(backup))
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"one", "two", "three"} {
		if _, err := log.Append("me", action, "T-1", nil); err != nil {
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-time.Hour)
	put := func(dir, name string, at time.Time) {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"leases.json", "requests.json", ticketFile, boxFile,
		"format", "route-shop/sandbox.owner", "route-shop/tickets/.new-1"} {
		put(backup, name, then)
	}
	put(data, "leases.json", then) // as old as the copy
	put(data, ticketFile, then.Add(-time.Hour))
	put(data, "requests.json", then.Add(time.Minute))
	return backup, data
}

// printed runs the command and returns what it writes to stdout.
func printed(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := run(t.Context(), args, nil)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

// snapshot holds the mode, the time and the content of everything below the folders.
func snapshot(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			i, err := d.Info()
			if err != nil {
				return err
			}
			var b []byte
			if !d.IsDir() {
				if b, err = os.ReadFile(path); err != nil {
					return err
				}
			}
			all[path] = fmt.Sprint(i.Mode(), i.ModTime().UnixNano(), string(b))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func TestRestoreCheckRefusesABrokenChain(t *testing.T) {
	backup, data := saved(t)
	file := audit.File(backup)
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(good), "\n")
	for name, c := range map[string]struct{ text, want string }{
		"changed": {strings.Replace(string(good), `"two"`, `"TWO"`, 1), "record 2 of its audit log was changed"},
		"removed": {lines[0] + lines[2], "record 2 of its audit log was removed"},
		"missing": {"", "no audit log"},
	} {
		if err := os.WriteFile(file, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if name == "missing" {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}
		out, err := printed(t, "--data", data, "restore", "--check", backup)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
		if out != "" {
			t.Errorf("%s: it printed %q", name, out)
		}
	}
}

func TestRestoreCheckChangesNoFile(t *testing.T) {
	backup, data := saved(t)
	before := snapshot(t, backup, data)
	if _, err := printed(t, "--data", data, "restore", "--check", backup); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, snapshot(t, backup, data)) {
		t.Error("the check changed a folder")
	}

	lost := filepath.Join(t.TempDir(), "lost")
	out, err := printed(t, "--data", lost, "restore", "--check", backup)
	if err != nil || strings.Contains(out, "skip") || !strings.Contains(out, "copy  requests.json\n") {
		t.Errorf("a lost data folder: %q, %v", out, err)
	}
	if _, err := os.Stat(lost); err == nil {
		t.Error("the check made the data folder")
	}

	if err := os.WriteFile(audit.File(backup), []byte("junk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before = snapshot(t, backup, data)
	if _, err := printed(t, "--data", data, "restore", "--check", backup); err == nil {
		t.Error("a broken log passes")
	}
	if !maps.Equal(before, snapshot(t, backup, data)) {
		t.Error("the check of a broken backup changed a folder")
	}
}

func TestRestoreCheckListsCopiedAndSkippedFiles(t *testing.T) {
	backup, data := saved(t)
	want := "the audit log is valid\n" +
		"copy  leases.json\n" +
		"skip  requests.json  (the data folder has a newer one)\n" +
		"copy  " + filepath.FromSlash(ticketFile) + "\n" +
		"copy  " + filepath.FromSlash(boxFile) + "\n"
	for _, args := range [][]string{
		{"--data", data, "restore", "--check", backup},
		{"--data", data, "--check", "restore", backup},
		{"restore", backup, "--check", "--data", data},
	} {
		if out, err := printed(t, args...); err != nil || out != want {
			t.Errorf("%q: got %q, %v, want %q", args, out, err, want)
		}
	}
	if _, err := printed(t, "restore", "--check", backup, "more"); err == nil || !strings.Contains(err.Error(), `does not know "more"`) {
		t.Error("an extra word:", err)
	}
	if _, err := printed(t, "restore", "--check"); err == nil || !strings.Contains(err.Error(), "needs the backup folder") {
		t.Error("no folder:", err)
	}
}

func TestRestoreNeedsCheck(t *testing.T) {
	backup, data := saved(t)
	before := snapshot(t, backup, data)
	out, err := printed(t, "--data", data, "restore", backup)
	if err == nil || !strings.Contains(err.Error(), "--check") || out != "" {
		t.Errorf("got %q, %v", out, err)
	}
	if !maps.Equal(before, snapshot(t, backup, data)) {
		t.Error("it changed a folder")
	}
}
