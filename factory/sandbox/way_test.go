package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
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
		u := k.watch("J", strings.NewReader(c.events), 5, make(chan struct{}), func(error) { stopped = true }, func(_ string, u contract.Usage) error { booked += u.USD; return nil }, func() {}).usage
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
		func(err error) { why = err }, func(string, contract.Usage) error { return errors.New("the day is over") }, func() {})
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

// The panel starts a run in its own process and goes on living. The next run is another process.
func TestTheFolderIsFreeAfterARun(t *testing.T) {
	data := t.TempDir()
	none := func(string) error { return nil }
	if err := (&core{data: data}).claim(none); err != nil {
		t.Fatal(err)
	}
	for _, f := range ports.AfterRun {
		f()
	}
	lock, err := os.OpenFile(filepath.Join(data, "sandbox.owner"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Error("the folder is still locked:", err)
	}
}

// The harness hides why a model said nothing, so the sandbox has to tell it.
func TestRefusedCallsAreExplained(t *testing.T) {
	const ready, no, used = `{"type":"ready"}` + "\n", `{"type":"refused","text":"status 400: too long"}` + "\n", `{"type":"usage","usd":0}` + "\n"
	for events, want := range map[string]string{
		ready + no:        "the worker ended with exit code 1; its last call to the model failed: status 400: too long",
		ready + no + used: "",
	} {
		s := (&core{spent: map[string]float64{}}).watch("J", strings.NewReader(events+`{"type":"end"}`), 0, make(chan struct{}), func(error) {}, func(string, contract.Usage) error { return nil }, func() {})
		got := ""
		if err := s.explain(ports.Outcome{ExitCode: 1}, nil); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
		if err := s.explain(ports.Outcome{}, nil); err != nil {
			t.Error("a worker that succeeded:", err)
		}
	}
}

// An entry that can never match must not look as if it worked.
func TestAllowHostsWithABadPort(t *testing.T) {
	for _, s := range []map[string]any{
		{"allow_hosts": []string{"example.com:https"}},
		{"allow_hosts": []string{"example.com:99999"}},
		{"allow_hosts": []string{"[::1]:443"}},
	} {
		if _, err := newCore(ports.Env{Settings: s}); err == nil {
			t.Error("accepted:", s)
		}
	}
	good := map[string]any{"allow_hosts": []string{"example.com", "*.example.com", "example.com:8443"}, "runtime": "gvisor"}
	if _, err := newCore(ports.Env{Settings: good}); err != nil {
		t.Error(err)
	}
}

// Without a limit nobody knows what a proxy that broke has spent. The meter has to hear of it.
func TestABrokenProxyWithoutALimit(t *testing.T) {
	var booked []contract.Usage
	stopped := false
	k := &core{spent: map[string]float64{}}
	k.watch("J", strings.NewReader(`{"type":"ready"}`+"\n"+`{"type":"usage","usd":2,"measured":true}`+"\n"), math.Inf(1), make(chan struct{}),
		func(error) { stopped = true }, func(_ string, u contract.Usage) error { booked = append(booked, u); return nil }, func() {})
	if !stopped || len(booked) != 2 || booked[1] != (contract.Usage{}) || k.spent["J"] != 2 {
		t.Errorf("%v %+v %v", stopped, booked, k.spent)
	}
}

// Removing a worker takes a while, and it goes on calling the model until then. So the proxy asks before
// each call, and a job that reached a limit gets no answer. The proxy here is a shell script.
func TestNoCallAfterALimit(t *testing.T) {
	for name, c := range map[string]struct {
		run, day float64
		want     string
	}{
		"below (control)": {5, 5, "yes"},
		"day":             {5, 1, ""},
		"run":             {1, 5, ""},
	} {
		ctx, done := audit.Watch(t.Context(), audit.Discard(), "test", "J", c.run, c.day)
		cmd := exec.Command("sh", "-c", `read config; echo '{"type":"ready"}'; echo '{"type":"usage","usd":2,"measured":true}'; echo '{"type":"ask"}'; echo '{"type":"limit","text":"asked"}'
read answer; echo '{"type":"refused","text":"'$answer'"}'; echo '{"type":"end"}'`)
		way := &proxy.Config{Model: &proxy.Upstream{Model: "m", Price: proxy.Price{Input: 1, Output: 1}, LimitUSD: 5}}
		asked := make(chan struct{})
		s, err := (&core{spent: map[string]float64{}}).start(ctx, cmd, way, ports.Run{Role: "writer"}, func(why error) {
			if why.Error() == "asked" { // the question before it has its answer, if there is one
				close(asked)
			}
		})
		if err != nil {
			t.Fatal(name, err)
		}
		<-asked
		if got := s.end(func() {}); got.refused != c.want || got.usage.USD != 2 || !way.Ask {
			t.Errorf("%s: %+v, want the answer %q", name, got, c.want)
		}
		done()
	}
}

// After a failover the log names the model that had each call, also the one that failed. A proxy that
// names none is an older image, and then the first model counts.
func TestTheLogNamesTheModelOfEachCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := audit.Watch(t.Context(), log, "test", "J", 5, 5)
	defer done()
	cmd := exec.Command("sh", "-c", `read config; echo '{"type":"ready"}'; echo '{"type":"usage","measured":true,"model":"one/large"}'
echo '{"type":"usage","usd":2,"measured":true,"model":"two/large"}'; echo '{"type":"usage","usd":1,"measured":true}'; echo '{"type":"end"}'`)
	way := &proxy.Config{Model: &proxy.Upstream{Model: "one/large", Price: proxy.Price{Input: 1, Output: 1}, LimitUSD: 5}}
	s, err := (&core{spent: map[string]float64{}}).start(ctx, cmd, way, ports.Run{Role: "writer"}, func(why error) { t.Error(why) })
	if err != nil {
		t.Fatal(err)
	}
	if got := s.end(func() {}); got.usage.USD != 3 || !got.usage.Measured {
		t.Errorf("%+v", got)
	}
	records, err := audit.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range records {
		var spend audit.Spend
		if r.Action != "usage" || json.Unmarshal(r.Detail, &spend) != nil {
			t.Fatalf("%+v", r)
		}
		got = append(got, fmt.Sprint(spend.Role, " ", spend.Model, " ", spend.Usage.USD))
	}
	if want := []string{"writer one/large 0", "writer two/large 2", "writer one/large 1"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
