package exam

import (
	"strings"
	"testing"
)

func TestCannotUseMoreThanThere(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "eggs", "2")
	before := read(t, f)
	for _, n := range []string{"5", "3", "-3"} {
		r := run(t, f, "use", "eggs", n)
		if r.code == 0 || strings.Contains(r.out+r.err, "goroutine ") {
			t.Errorf("use %s: exit %d\n%s%s", n, r.code, r.out, r.err)
		}
		if strings.TrimSpace(r.out+r.err) == "" {
			t.Errorf("use %s: no message", n)
		}
		if read(t, f) != before {
			t.Fatalf("use %s changed the file:\n%s", n, read(t, f))
		}
	}
	ok(t, f, "use", "eggs", "1")
	ok(t, f, "use", "eggs", "1")
	if l := strings.Fields(line(ok(t, f, "list"), "eggs")); len(l) < 2 || l[1] != "0" {
		t.Fatalf("got %v", l)
	}
}
