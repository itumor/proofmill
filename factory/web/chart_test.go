package web

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

var tickText = regexp.MustCompile(`<text class="tick" x="(\d+)" y="\d+" dy="4">([^<]*)</text>`)

// costPage returns the page Cost after a day that cost usd, the numbers beside the lines of its
// chart, and the x where they end.
func costPage(t *testing.T, usd, limit float64) (page string, numbers []string, x int) {
	t.Helper()
	p := newPanel(t)
	p.s.env.Config.Limits = config.Limits{"usd_per_day": limit}
	if _, err := p.s.log.Append("x", "usage", "A-1", map[string]any{"usage": map[string]any{"usd": usd, "measured": true}}); err != nil {
		t.Fatal(err)
	}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	code, page := p.get(vera, "/cost")
	for _, m := range tickText.FindAllStringSubmatch(page, -1) {
		x, _ = strconv.Atoi(m[1])
		numbers = append(numbers, m[2])
	}
	if code != 200 || len(numbers) < 3 {
		t.Fatalf("status %d, numbers %q in %s", code, numbers, page)
	}
	return page, numbers, x
}

func TestCostChartWholeNumbers(t *testing.T) {
	page, numbers, _ := costPage(t, 299.53, 20)
	if !slices.Contains(numbers, "300") || strings.Contains(strings.Join(numbers, " "), ".") {
		t.Errorf("beside the lines: %q", numbers)
	}
	if !regexp.MustCompile(`<text class="top"[^>]*>299\.53</text>`).MatchString(page) || !strings.Contains(page, `<td class="n">299.53</td>`) {
		t.Errorf("the bar and the table keep two decimals: %s", page)
	}
}

func TestCostChartWideNumbers(t *testing.T) {
	for _, c := range []struct {
		usd, limit float64
		highest    string
	}{{12345, 20, "15000"}, {99999, 20, "100000"}, {99999, 190000, "200000"}} {
		_, numbers, x := costPage(t, c.usd, c.limit)
		if last := numbers[len(numbers)-1]; last != c.highest {
			t.Errorf("a day of %v: the highest line is %q, not %q", c.usd, last, c.highest)
		}
		for _, n := range numbers {
			if x < 7*len(n) {
				t.Errorf("a day of %v: %q ends at %d and starts outside the picture", c.usd, n, x)
			}
		}
	}
}

func TestCostChartSmallNumbers(t *testing.T) {
	_, numbers, _ := costPage(t, .4, 20)
	for _, n := range numbers {
		if !regexp.MustCompile(`^\d\.\d\d$`).MatchString(n) {
			t.Errorf("%q has no two decimals, in %q", n, numbers)
		}
	}
	if !slices.Contains(numbers, "0.40") {
		t.Errorf("beside the lines: %q", numbers)
	}
}
