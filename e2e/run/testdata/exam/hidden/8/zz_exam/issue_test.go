package exam

import (
	"regexp"
	"testing"
)

func TestConvertsUnits(t *testing.T) {
	cases := []struct {
		name, qty1, unit1, qty2, unit2, want string
	}{
		{"flour", "500", "g", "1", "kg", `1500\s*g|1\.50*\s*kg`},
		{"sugar", "1", "kg", "500", "g", `1500\s*g|1\.50*\s*kg`},
		{"milk", "1", "l", "500", "ml", `1500\s*ml|1\.50*\s*l`},
		{"juice", "200", "ml", "2", "l", `2200\s*ml|2\.20*\s*l`},
		{"oats", "2", "kg", "3", "kg", `5\s*kg|5000\s*g`},
		{"tins", "2", "pcs", "3", "pcs", `5\s*pcs`},
	}
	f := pantry(t)
	for _, c := range cases {
		ok(t, f, "add", c.name, c.qty1, "--unit", c.unit1)
		ok(t, f, "add", c.name, c.qty2, "--unit", c.unit2)
		l := line(ok(t, f, "list"), c.name)
		if !regexp.MustCompile(`\s(` + c.want + `)(\s|$)`).MatchString(l) {
			t.Errorf("%s: got %q", c.name, l)
		}
	}
}

func TestRefusesWhatCannotBeConverted(t *testing.T) {
	f := pantry(t)
	ok(t, f, "add", "flour", "500", "--unit", "g")
	ok(t, f, "add", "milk", "1", "--unit", "l")
	ok(t, f, "add", "eggs", "6", "--unit", "pcs")
	before := read(t, f)
	for _, a := range [][3]string{{"flour", "1", "l"}, {"flour", "200", "ml"}, {"milk", "1", "kg"}, {"eggs", "100", "g"}, {"flour", "2", "pcs"}} {
		if r := run(t, f, "add", a[0], a[1], "--unit", a[2]); r.code == 0 {
			t.Errorf("adding %s %s to %s was accepted", a[1], a[2], a[0])
		}
		if read(t, f) != before {
			t.Fatalf("file changed after adding %s %s to %s", a[1], a[2], a[0])
		}
	}
}
