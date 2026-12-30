package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chart runs the command as a person does, in a folder without a factory.yaml.
func chart(t *testing.T, name, version, dir string) error {
	t.Helper()
	return run(t.Context(), []string{"chart", "--name", name, "--version", version, "--dir", dir}, nil)
}

func TestChart(t *testing.T) {
	dir := t.TempDir()
	if err := chart(t, "web-shop", "0.1.0", dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) != 1 {
		t.Errorf("more than Chart.yaml was written: %v %v", list, err)
	}
}

func TestChartTakesEveryGoodNameAndVersion(t *testing.T) {
	for _, c := range [][2]string{{"a", "0.0.0"}, {"null", "1.2.3"}, {"web2", "1.2.3-rc.1+build.05"}, {strings.Repeat("a", 63), "10.20.30--1"}, {"web", "0.0.0-0.a"}} {
		if err := chart(t, c[0], c[1], t.TempDir()); err != nil {
			t.Errorf("%q: %v", c, err)
		}
	}
}

func TestChartRefusesABadNameOrVersion(t *testing.T) {
	dir := t.TempDir()
	refused := func(name, version, want string) {
		t.Helper()
		if err := chart(t, name, version, dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("name %q, version %q: got %v, want %s", name, version, err, want)
		}
	}
	refused("Web/App", "0.1.0", `"Web/App"`)
	for _, name := range []string{"", "Web", "web/app", "../web", ".", "web.app", "web_app", "web app", "-web", "web-", "7web", "wéb", "web\n", "web\"\nversion: \"9.9.9", strings.Repeat("a", 64)} {
		refused(name, "0.1.0", "name")
	}
	for _, version := range []string{"", "1", "1.2", "v1.2.3", "1.2.3.4", "01.2.3", "1.2.3-01", "1.2.3-", "1.2.3+", "1.2.x", "latest", " 1.2.3", "1.2.3\n", "1.2.3\"\nname: \"x",
		"99999999999999999999.0.0", "0.0.0-0", "0.0.0-0+build"} { // the last three are versions, but helm lint refuses them
		refused("web", version, "version")
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
		t.Errorf("a refused call wrote %v %v", list, err)
	}
}

func TestChartNeverOverwrites(t *testing.T) {
	const mine = "name: mine\n"
	dir := t.TempDir()
	file := filepath.Join(dir, "Chart.yaml")
	if err := os.WriteFile(file, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	toFile, toNothing, toDir := filepath.Join(links, "file"), filepath.Join(links, "nothing"), filepath.Join(links, "dir")
	gone := filepath.Join(links, "gone.yaml")
	for _, d := range []string{toFile, toNothing} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{filepath.Join(toFile, "Chart.yaml"): file, filepath.Join(toNothing, "Chart.yaml"): gone, toDir: dir} {
		if err := os.Symlink(target, link); err != nil {
			t.Skip(err)
		}
	}
	for why, d := range map[string]string{"a file": dir, "a link to a file": toFile, "a link to nothing": toNothing, "a link to its folder": toDir} {
		if err := chart(t, "web", "0.1.0", d); !errors.Is(err, fs.ErrExist) {
			t.Errorf("%s: %v", why, err)
		}
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != mine {
		t.Errorf("the file of a person is now %q %v", got, err)
	}
	if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Error("it wrote through a link:", err)
	}
}

func TestChartNeedsAFolderAndNothingElse(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	if err := chart(t, "web", "0.1.0", gone); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a folder that is not there:", err)
	}
	if err := chart(t, "web", "0.1.0", ""); err == nil || !strings.Contains(err.Error(), "--dir") {
		t.Error("no folder:", err)
	}
	dir := t.TempDir()
	if err := run(t.Context(), []string{"chart", "--name", "web", "--version", "0.1.0", "--dir", dir, "extra"}, nil); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Error("a word that means nothing is ignored:", err)
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
		t.Errorf("a refused call wrote %v %v", list, err)
	}
}
