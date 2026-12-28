package exam

import (
	"errors"
	"strings"
	"testing"

	"example.com/larder"
)

func TestUseUnknownItem(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "rice", "5")
	before := read(t, f)
	r := run(t, f, "use", "lentils", "1")
	all := r.out + r.err
	if r.code != 1 || strings.Contains(all, "goroutine ") {
		t.Fatalf("exit %d, want 1 and no panic:\n%s", r.code, all)
	}
	if !strings.Contains(all, "lentils") {
		t.Errorf("message does not name the item: %q", all)
	}
	if read(t, f) != before {
		t.Error("file changed")
	}
}

func TestUseUnknownItemInLibrary(t *testing.T) {
	p := &larder.Pantry{}
	if err := p.Use("lentils", 1); !errors.Is(err, larder.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestUseStillWorks(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "rice", "5")
	ok(t, f, "use", "rice", "2")
	if l := strings.Fields(line(ok(t, f, "list"), "rice")); len(l) < 2 || l[1] != "3" {
		t.Fatalf("got %v", l)
	}
}
