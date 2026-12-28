package exam

import (
	"encoding/json"
	"testing"
	"time"
)

// The dates are all counted from the same moment.
var start = time.Now().UTC()

func date(days int) string { return start.AddDate(0, 0, days).Format("2006-01-02") }

func decode(t *testing.T, out string) []map[string]any {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("not a JSON array: %v\n%s", err, out)
	}
	if items == nil {
		t.Fatalf("want an array, got %q", out)
	}
	return items
}

func check(t *testing.T, got map[string]any, name string, qty float64, unit, expires string) {
	t.Helper()
	str := func(k string) string { s, _ := got[k].(string); return s }
	if str("name") != name || got["qty"] != qty || str("unit") != unit || str("expires") != expires {
		t.Errorf("got %v, want %s %v %q %q", got, name, qty, unit, expires)
	}
}

func TestListJSON(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "rice", "500", "--unit", "g", "--expires", date(40))
	ok(t, f, "add", "eggs", "2")
	ok(t, f, "use", "eggs", "2")
	items := decode(t, ok(t, f, "list", "--json"))
	if len(items) != 2 {
		t.Fatalf("got %v", items)
	}
	check(t, items[0], "eggs", 0, "", "")
	check(t, items[1], "rice", 500, "g", date(40))
}

func TestExpiringJSON(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "apples", "4", "--expires", date(5))
	ok(t, f, "add", "brie", "1", "--expires", date(2))
	ok(t, f, "add", "rice", "1", "--expires", date(40))
	items := decode(t, ok(t, f, "expiring", "--json"))
	if len(items) != 2 {
		t.Fatalf("got %v", items)
	}
	check(t, items[0], "brie", 1, "", date(2))
	check(t, items[1], "apples", 4, "", date(5))
	for _, args := range [][]string{{"expiring", "--days", "3", "--json"}, {"expiring", "--json", "--days", "3"}} {
		if items := decode(t, ok(t, f, args...)); len(items) != 1 {
			t.Errorf("%v: got %v", args, items)
		}
	}
}

func TestEmptyJSON(t *testing.T) {
	f := pantry(t)
	for _, cmd := range []string{"list", "expiring"} {
		if items := decode(t, ok(t, f, cmd, "--json")); len(items) != 0 {
			t.Errorf("%s: got %v", cmd, items)
		}
	}
}

func TestPlainListUnchanged(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "rice", "500", "--unit", "g")
	if l := line(ok(t, f, "list"), "rice"); l == "" {
		t.Error("plain list lost the item line")
	}
}
