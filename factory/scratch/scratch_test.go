package scratch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestRemovesOnlyItsOwnFolder(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)
	beside := filepath.Join(parent, "beside")
	write(t, beside)
	other, _, err := In(parent, "job-")
	if err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() (string, func() error, error){
		"Dir":          func() (string, func() error, error) { return Dir("job-") },
		"In":           func() (string, func() error, error) { return In(parent, "job-") },
		"In no parent": func() (string, func() error, error) { return In("", "job-") },
	} {
		dir, remove, err := open()
		if err != nil {
			t.Fatal(name, err)
		}
		if filepath.Dir(dir) != parent || !strings.HasPrefix(filepath.Base(dir), "job-") || dir == other {
			t.Errorf("%s made %s", name, dir)
		}
		if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "a", "b", "file"))
		if err := remove(); err != nil {
			t.Error(name, err)
		}
		if there(t, dir) {
			t.Errorf("%s: the folder is still there", name)
		}
		if !there(t, beside) || !there(t, other) || !there(t, parent) {
			t.Errorf("%s: more than the folder is gone", name)
		}
	}
	if dir, remove, err := In(filepath.Join(parent, "missing"), "job-"); err == nil || dir != "" || remove() != nil {
		t.Errorf("a parent that is not there: %q %v", dir, err)
	}
}

func TestASecondCallRemovesNothing(t *testing.T) {
	dir, remove, err := In(t.TempDir(), "job-")
	if err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil || there(t, dir) {
		t.Fatal("the first call did not remove the folder:", err)
	}
	if err := remove(); err != nil {
		t.Error("the second call:", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil { // somebody else got the same path
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "file"))
	if err := remove(); err != nil || !there(t, filepath.Join(dir, "file")) {
		t.Error("a later call removed the folder of somebody else:", err)
	}
}

func TestALinkIsNotFollowed(t *testing.T) {
	outside := t.TempDir()
	kept := filepath.Join(outside, "kept")
	write(t, kept)
	dir, remove, err := In(t.TempDir(), "job-")
	if err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"folder": outside, "file": kept} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := remove(); err != nil || there(t, dir) {
		t.Error("the folder is still there:", err)
	}
	if !there(t, kept) {
		t.Error("what a link points to is gone")
	}
}
