package results

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// waits is a ticket whose plan has this class and waits for an approval. It began so long after begin.
func waits(job, class string, after time.Duration) []audit.Record {
	recs := tape(job, start, `plan {"plan":{"risk_class":"`+class+`","changes":[{"repo":"a/app"}]}}`, `approval.wanted {}`)
	for i := range recs {
		recs[i].At = begin.Add(after + time.Duration(i)*time.Minute).Format(time.RFC3339Nano)
	}
	return recs
}

// block returns the lines of the waiting block that People writes, without its head.
func block(t *testing.T, now time.Time, recs ...[]audit.Record) []string {
	t.Helper()
	var b strings.Builder
	People(&b, Of(slices.Concat(recs...), cfg, now), nil, now)
	_, after, ok := strings.Cut(b.String(), "\nWaiting, ")
	head, lines, _ := strings.Cut(after, "\n")
	if !ok || !strings.Contains(head, "does not change the start order") {
		t.Fatalf("no waiting block in %q", b.String())
	}
	return strings.Split(strings.TrimSpace(lines), "\n")
}

func inOrder(t *testing.T, lines []string, want ...string) {
	t.Helper()
	if len(lines) != len(want) {
		t.Fatalf("%d lines, wanted %d: %q", len(lines), len(want), lines)
	}
	for i, w := range want {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), w) {
			t.Errorf("line %d is %q, wanted %q", i, lines[i], w)
		}
	}
}

func TestWaitingRisk(t *testing.T) {
	now := begin.Add(50 * time.Hour)
	inOrder(t, block(t, now, waits("a-app-1", "data_deletion", 0), waits("a-app-2", "docs", 0), waits("a-app-3", "code", 0),
		tape("a-app-4", start, plan, allowed, passed, opened)), // has a request, so it does not wait for a place
		"a-app-2: score 1 = impact 0 + urgency 2 - risk 1 - cost 0 (class docs)",
		"a-app-3: score 0 = impact 0 + urgency 2 - risk 2 - cost 0 (class code)",
		"a-app-1: score -7 = impact 0 + urgency 2 - risk 9 - cost 0 (class data_deletion)")

	// A ticket that is too old to be named among what needs a person still waits.
	late := begin.Add(2 * Recent)
	inOrder(t, block(t, late, waits("a-app-1", "docs", 0)), "a-app-1: score 59 ")

	var b strings.Builder
	People(&b, Of(tape("a-app-4", start, plan, allowed, passed, opened), cfg, now), []string{"a-app-4"}, now)
	if strings.Contains(b.String(), "Waiting, ") {
		t.Errorf("a block without a waiting ticket: %s", b.String())
	}
}

func TestWaitingArrival(t *testing.T) {
	now := begin.Add(5 * time.Hour)
	first, second, third := waits("a-app-7", "code", 0), waits("a-app-3", "code", time.Hour), waits("a-app-5", "code", 2*time.Hour)
	inOrder(t, block(t, now, first, second, third), "a-app-7: score -2 ", "a-app-3: score -2 ", "a-app-5: score -2 ")
	// News about the first ticket does not cost it its place.
	first[len(first)-1].At = begin.Add(4 * time.Hour).Format(time.RFC3339Nano)
	inOrder(t, block(t, now, first, second, third), "a-app-7: ", "a-app-3: ", "a-app-5: ")
}

func TestWaitingUnknownRisk(t *testing.T) {
	const day = 24 * time.Hour
	now := begin.Add(25 * day)
	noPlan := tape("a-app-2", start, `job.waiting {"result":{"reason":"limit open_requests is 1"}}`)
	lines := block(t, now, waits("a-app-1\x1b[2J", `odd\u001b[2J`, 0), noPlan, waits("a-app-3", "factory_policy", 24*day))
	inOrder(t, lines, "a-app-3: score -9 ", "a-app-1", "a-app-2: ")
	if all := strings.Join(lines, "\n"); strings.Contains(all, "\x1b") || !strings.Contains(lines[1], "is not known, so last") || !strings.Contains(lines[2], "no class yet, so last") {
		t.Errorf("%q", all)
	}
}
