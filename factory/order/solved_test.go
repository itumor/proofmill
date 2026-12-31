package order

import (
	"slices"
	"testing"
	"time"
)

func (s *story) twins(t *testing.T, n int, labels ...string) (keys []string) {
	t.Helper()
	list, err := Twins(s.recs, settings(4), s.now(), key(n), labels)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range list {
		if !slices.Equal(w.Requests, []string{address(1)}) || w.Merged.IsZero() {
			t.Errorf("%+v", w)
		}
		keys = append(keys, w.Key)
	}
	return keys
}

func TestSolvedOnlyBySameThing(t *testing.T) {
	two := func() *story { return new(story).tells(1, table).tells(2, show) }
	done := func(s *story) *story { return s.works(1).opened(1).ends(1, "merged") }
	for name, c := range map[string]struct {
		s      *story
		n      int
		labels []string
		want   bool
	}{
		"the model says it":              {s: done(two().named(2, Same, 1, quote)), n: 2, want: true},
		"the model says it later":        {s: done(two()).named(2, Same, 1, quote), n: 2, want: true},
		"a label says it":                {s: done(two()), n: 2, labels: []string{"same:A-APP-1"}, want: true},
		"a label of the other one":       {s: done(new(story).tells(1, table, "same:a-app-2").tells(2, show)), n: 2, want: true},
		"nobody says it":                 {s: done(two()), n: 2},
		"it only needs the other one":    {s: done(two().named(2, Needs, 1, quote)), n: 2, labels: []string{"after:a-app-1"}},
		"a person took it back":          {s: done(two().named(2, Same, 1, quote)), n: 2, labels: []string{"free:a-app-1"}},
		"the older one waits for nobody": {s: two().named(2, Same, 1, quote).works(2).opened(2).ends(2, "merged"), n: 1},
		"the request is open":            {s: two().named(2, Same, 1, quote).works(1).opened(1), n: 2},
		"the request was closed":         {s: two().named(2, Same, 1, quote).works(1).opened(1).ends(1, "closed"), n: 2},
		"the plan is newer":              {s: done(two().named(2, Same, 1, quote)).add(2, "gate.start", `{"allow":true}`).tells(2, show), n: 2},
		"it has a request itself":        {s: done(two().named(2, Same, 1, quote)).works(2).opened(2), n: 2},
	} {
		if got := c.s.twins(t, c.n, c.labels...); (len(got) == 1) != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestSolvedTicketFulfillsAfter(t *testing.T) {
	s := new(story).asks(1, "a.go").asks(2, "b.go", "same:a-app-1").asks(3, "b.go", "after:a-app-2")
	const waits = "waits for a-app-2: label after:a-app-2"
	s.works(1).opened(1).ends(1, "merged")
	s.may(t, 0, 3, "b.go", waits, "after:a-app-2")
	s.add(2, "job.solved", `{"result":{"state":"solved","reason":"a-app-1 solved it already"}}`)
	s.may(t, 0, 3, "b.go", "", "after:a-app-2")
	if got := s.twins(t, 3, "same:a-app-2"); len(got) != 0 { // it has no merge of its own
		t.Errorf("solved by %v", got)
	}
	s.add(2, "gate.start", `{"allow":true}`) // somebody opened it again
	s.may(t, time.Minute, 3, "b.go", waits, "after:a-app-2")
}
