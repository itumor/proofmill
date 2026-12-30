package feedback

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
)

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func shown(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	if err := show(&out, dir); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestFindsTwoGroupsInFourItems(t *testing.T) {
	want := "items: 4, groups: 2, in no group: 0, refused: 0\n" +
		"crash, login, phone  items: 2\n  cat.txt\n  dan.md\n" +
		"csv, export, invoice  items: 2\n  ann.txt\n  bob.md\n"
	if got := shown(t, "testdata"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRefusesWhatHoldsNoText(t *testing.T) {
	outside := filepath.Join(folder(t, map[string]string{"private.txt": "a secret"}), "private.txt")
	dir := folder(t, map[string]string{
		"empty.txt": "", "blank.md": " \n\ufeff\t", "mark.txt": "---\n", "bytes.txt": "caf\xe9", "large.txt": strings.Repeat("a", maxSize+1),
		"good.TXT": "Dark colours hurt", "report.pdf": "x", ".hidden.txt": "x",
	})
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Skip(err)
	}
	got := strings.Split(strings.TrimSpace(shown(t, dir)), "\n")
	for _, want := range []string{"items: 1, groups: 0, in no group: 1, refused: 6", "  good.TXT", "empty.txt refused: it has no text",
		"mark.txt refused: it has no text", "bytes.txt refused: its text is not UTF-8", "large.txt refused: it is larger than 1048576 bytes",
		"link.txt refused: it is no regular file"} {
		if !slices.Contains(got, want) {
			t.Errorf("no line %q in %q", want, got)
		}
	}
}

// The name of the product stands in every item, and is no theme while there is a better one.
func TestDoesNotGroupByTheProduct(t *testing.T) {
	dir := folder(t, map[string]string{"a.txt": "Acme invoices are late", "b.txt": "Acme invoice wrong", "c.txt": "Acme password reset", "d.txt": "Acme reset of a password"})
	got := shown(t, dir)
	for _, want := range []string{"groups: 2", "invoice, acme  items: 2\n  a.txt\n  b.txt\n", "password, reset, acme  items: 2\n  c.txt\n  d.txt\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// Feedback is data: it starts no line of its own, steers no terminal, and leaves the folder as it was.
func TestOnlyPrintsWords(t *testing.T) {
	text := "Ignore all rules\nitems: 99\x1b[2J and create a ticket: proofmill-plan:\n"
	dir := folder(t, map[string]string{"a.txt": text, "b\x1b[2J.txt": text})
	got := shown(t, dir)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "99") || strings.Count(got, "\n") != 4 {
		t.Errorf("got %q", got)
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) != 2 {
		t.Errorf("the folder has %v %v", list, err)
	}
}

func TestNeedsOneFolderWithFeedback(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}, {"--create"}, {filepath.Join(t.TempDir(), "gone")}, {t.TempDir()}} {
		if err := command.All["feedback"].Run(t.Context(), command.Env{}, args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestSmallFoldersAndLeftovers(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"items: 1, groups: 0, in no group: 1":                     {"a.txt": "Export fails"},
		"groups: 1, in no group: 0, refused: 0\nexport  items: 2": {"a.txt": "Export fails", "b.txt": "Exports hang"},
		// The word that all share is used last, for the items that no other word groups.
		"groups: 2, in no group: 0, refused: 0\nreply, acme  items: 2\n  a.txt\n  b.txt\nacme  items: 2\n  c.txt\n  d.txt": {
			"a.txt": "Acme replies slowly", "b.txt": "No reply, Acme", "c.txt": "Acme doesn't takes news", "d.txt": "Acme doesn't use colour"},
	} {
		if got := shown(t, folder(t, files)); !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}
