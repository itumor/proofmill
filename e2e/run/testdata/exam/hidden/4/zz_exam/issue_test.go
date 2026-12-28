package exam

import (
	"strings"
	"testing"
	"time"
)

func TestExpiringIncludesToday(t *testing.T) {
	// Try again if the date changes while we are at it.
	for {
		now := time.Now().UTC()
		date := func(days int) string { return now.AddDate(0, 0, days).Format("2006-01-02") }
		f := pantry(t)
		for name, days := range map[string]int{"old": -1, "yogurt": 0, "soup": 3, "ham": 4} {
			ok(t, f, "add", name, "1", "--expires", date(days))
		}
		three := ok(t, f, "expiring", "--days", "3")
		zero := ok(t, f, "expiring", "--days", "0")
		week := ok(t, f, "expiring")
		if time.Now().UTC().Day() != now.Day() {
			continue
		}
		expect := func(out, label string, want ...string) {
			t.Helper()
			for _, name := range []string{"old", "yogurt", "soup", "ham"} {
				wanted := strings.Contains(" "+strings.Join(want, " ")+" ", " "+name+" ")
				if (line(out, name) != "") != wanted {
					t.Errorf("%s: %s listed=%v, want %v\n%s", label, name, !wanted, wanted, out)
				}
			}
		}
		expect(three, "--days 3", "yogurt", "soup")
		expect(zero, "--days 0", "yogurt")
		expect(week, "default", "yogurt", "soup", "ham")
		return
	}
}
