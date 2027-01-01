package run

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Two installations with a data folder each share one repo and the same three tickets. They start together, and each
// ticket is built by exactly one of them and gets one request.
func TestTwoFactoriesThreeTickets(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 3)
	var both []*factory
	for range 2 {
		x := newFactory(t, f, f.url, repo, repair, "", "limits: { parallel: 3 }\n")
		x.config(t, "repos: [factory/"+repo+"] }\n", "repos: [factory/"+repo+"] }\n    reserve_tickets: true\n")
		for i := 1; i <= 3; i++ {
			x.ticket(t, i, ticket(i, "wrong result"))
		}
		both = append(both, x)
	}
	check := func(when string) {
		t.Helper()
		branches, pulls := f.seen(t, repo)
		slices.Sort(branches)
		if !slices.Equal(branches, []string{"proofmill/T-1", "proofmill/T-2", "proofmill/T-3"}) || len(pulls) != 3 {
			t.Errorf("%s: branches %v and %d requests", when, branches, len(pulls))
		}
		if a, b := both[0].rounds(t), both[1].rounds(t); a+b != 3 {
			t.Errorf("%s: the work was judged %d and %d times", when, a, b)
		}
	}
	one, a := both[0].start(t)
	two, b := both[1].start(t)
	for _, r := range []struct {
		err error
		out fmt.Stringer
	}{{one.Wait(), a}, {two.Wait(), b}} {
		if r.err != nil && !strings.Contains(r.out.String(), "another factory has this ticket") {
			t.Errorf("%v %s", r.err, r.out)
		}
	}
	check("after the first runs")
	for i := 1; i <= 3; i++ {
		if got := f.file(t, repo, fmt.Sprintf("proofmill/T-%d", i), program(i)); !strings.Contains(got, "$1 * $2") {
			t.Errorf("branch %d holds %q", i, got)
		}
	}
	for _, x := range both { // the requests are open, so nothing is free
		if out, err := x.run(t); err != nil && !strings.Contains(out, "another factory has this ticket") {
			t.Error(err, out)
		}
	}
	check("after one more run of each")
}
