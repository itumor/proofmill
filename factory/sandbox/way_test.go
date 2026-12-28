package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/contract"
)

func TestSpending(t *testing.T) {
	const ready, used, end = `{"type":"ready"}` + "\n", `{"type":"usage","output_tokens":7,"usd":2,"measured":true}` + "\n", `{"type":"end"}` + "\n"
	for name, c := range map[string]struct {
		events   string
		usd      float64
		measured bool
		stopped  bool
	}{
		"whole":        {ready + used + end, 2, true, false},
		"proxy killed": {ready + used, 5, false, true},
		"long line":    {ready + used + strings.Repeat("x", 2<<20) + "\n" + used + end, 5, false, true},
		"never ready":  {"", 0, false, false},
	} {
		k := &core{spent: map[string]float64{}}
		stopped := false
		booked := 0.0
		u := k.watch("J", strings.NewReader(c.events), 5, make(chan struct{}), func(error) { stopped = true }, func(u contract.Usage) error { booked += u.USD; return nil })
		if booked != u.USD {
			t.Errorf("%s: the meter saw %v of %v", name, booked, u.USD)
		}
		if u.USD != c.usd || k.spent["J"] != c.usd || u.Measured != c.measured || stopped != c.stopped {
			t.Errorf("%s: %+v, spent %v, stopped %v", name, u, k.spent, stopped)
		}
	}
}

func TestTheMeterOfTheRunStopsIt(t *testing.T) {
	var why error
	(&core{spent: map[string]float64{}}).watch("J", strings.NewReader(`{"type":"ready"}`+"\n"+`{"type":"usage","usd":1}`+"\n"+`{"type":"end"}`), 5, make(chan struct{}),
		func(err error) { why = err }, func(contract.Usage) error { return errors.New("the day is over") })
	if why == nil || why.Error() != "the day is over" {
		t.Error(why)
	}
}

func TestClaim(t *testing.T) {
	data := t.TempDir()
	c := &core{data: data}
	if c.claim(func(string) error { return errors.New("Docker is down") }) == nil {
		t.Fatal("a failed cleanup is not reported")
	}
	reaped := ""
	if err := c.claim(func(owner string) error { reaped = owner; return nil }); err != nil || reaped == "" {
		t.Fatal("the next run does not try again:", err)
	}
	// The planner of the same job has a provider of its own.
	other := &core{data: data}
	if err := other.claim(func(string) error { return errors.New("it would remove the sandboxes of its own job") }); err != nil || other.owner != c.owner {
		t.Error("a second provider of the same router is refused:", err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "sandbox.owner")); string(b) != reaped || c.owner != reaped {
		t.Errorf("%q %q %q", b, reaped, c.owner)
	}
	// Another process: its claims start empty, and its open file is not ours.
	ours := claims.of[data]
	delete(claims.of, data)
	if err := (&core{data: data}).claim(func(string) error { return nil }); err == nil {
		t.Error("two routers work with one data folder")
	}
	ours.lock.Close()
	next := &core{data: data}
	if err := next.claim(func(owner string) error { reaped = "again " + owner; return nil }); err != nil || reaped != "again "+c.owner {
		t.Error("what the old router left is not removed:", err, reaped)
	}
}
