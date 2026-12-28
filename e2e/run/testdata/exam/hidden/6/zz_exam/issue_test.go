package exam

import (
	"regexp"
	"strings"
	"testing"
)

// entry returns the line of the shopping list that mentions the item.
func entry(out, name string) string {
	re := regexp.MustCompile(`(^|[^A-Za-z])` + name + `($|[^A-Za-z])`)
	for _, l := range strings.Split(out, "\n") {
		if re.MatchString(l) {
			return l
		}
	}
	return ""
}

func has(line, number string) bool {
	return regexp.MustCompile(`(^|[^0-9.-])` + number + `($|[^0-9.]|\.($|[^0-9]))`).MatchString(line)
}

func expect(t *testing.T, out string, want map[string]string) {
	t.Helper()
	for _, name := range []string{"eggs", "rice", "salt", "coffee", "oil"} {
		l, n := entry(out, name), want[name]
		switch {
		case n == "" && l != "":
			t.Errorf("%s should not be listed: %q", name, l)
		case n != "" && !has(l, n):
			t.Errorf("%s: want %s to buy, got %q\n%s", name, n, l, out)
		}
	}
}

func TestShoppingList(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "eggs", "2")
	ok(t, f, "add", "rice", "500", "--unit", "g")
	ok(t, f, "add", "salt", "5")
	ok(t, f, "add", "coffee", "1")
	ok(t, f, "add", "oil", "1")
	ok(t, f, "use", "coffee", "1")
	expect(t, ok(t, f, "shopping"), nil)

	ok(t, f, "min", "eggs", "6")
	ok(t, f, "min", "rice", "1000")
	ok(t, f, "min", "salt", "5")
	ok(t, f, "min", "coffee", "2")
	expect(t, ok(t, f, "shopping"), map[string]string{"eggs": "4", "rice": "500", "coffee": "2"})

	// The minimum survives adding and using.
	ok(t, f, "add", "eggs", "4")
	ok(t, f, "use", "salt", "2")
	expect(t, ok(t, f, "shopping"), map[string]string{"rice": "500", "salt": "2", "coffee": "2"})
	ok(t, f, "use", "eggs", "5")
	expect(t, ok(t, f, "shopping"), map[string]string{"eggs": "5", "rice": "500", "salt": "2", "coffee": "2"})

	// Zero switches it off.
	ok(t, f, "min", "eggs", "0")
	expect(t, ok(t, f, "shopping"), map[string]string{"rice": "500", "salt": "2", "coffee": "2"})
	if line(ok(t, f, "list"), "oil") == "" {
		t.Error("list lost an item")
	}
}
