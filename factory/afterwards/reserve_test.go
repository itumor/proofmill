package afterwards

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
	"github.com/itumor/proofmill/factory/router"
)

// reservations opens those of one factory, whose clock is late by so much.
func (x *scene) reservations(data string, late time.Duration) (*reserve.Store, reserve.Place) {
	x.t.Helper()
	env := ports.Env{Config: x.env.Config, Route: x.env.Config.Routes[0]}
	f, err := router.Forge(env)
	if err != nil {
		x.t.Fatal(err)
	}
	store, err := reserve.Open(data, outgoing.New(env, nil), func(action, job string, detail any) error {
		if data != x.env.Data {
			return nil
		}
		_, err := x.log.Append("test", action, job, detail)
		return err
	})
	if err != nil {
		x.t.Fatal(err)
	}
	store.Now = func() time.Time { return time.Now().Add(late) }
	return store, router.PlaceOf(f, "acme/app")
}

// rival takes a ticket as another factory that saw no sign of this one for the whole wait.
func (x *scene) rival(key string) {
	x.t.Helper()
	data := x.t.TempDir()
	store, place := x.reservations(data, 0)
	if _, err := store.Take(x.t.Context(), place, key); !errors.As(err, new(*reserve.Busy)) {
		x.t.Fatalf("the ticket is not taken: %v", err)
	}
	store, place = x.reservations(data, reserve.Wait+time.Minute)
	if _, err := store.Take(x.t.Context(), place, key); err != nil {
		x.t.Fatal(err)
	}
}

func (x *scene) count(action string) (n int) {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

func TestTheOldOwnerMergesNothing(t *testing.T) {
	registered(t)
	for name, c := range map[string]struct {
		before func(x *scene, store *reserve.Store, place reserve.Place) error
		merges bool
	}{
		"it has the ticket": {func(x *scene, s *reserve.Store, p reserve.Place) error {
			_, err := s.Take(t.Context(), p, "new-0")
			return err
		}, true},
		"the request is older than the setting": {func(*scene, *reserve.Store, reserve.Place) error { return nil }, true},
		"another factory took it over": {func(x *scene, s *reserve.Store, p reserve.Place) error {
			_, err := s.Take(t.Context(), p, "new-0")
			x.rival("new-0")
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			x := newScene(t, "acme/app")
			x.env.Config.Routes[0].ReserveTickets = true
			earned(t, x, "acme/app")
			store, place := x.reservations(x.env.Data, 0)
			if err := c.before(x, store, place); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := x.look(Options{Merge: true}); err != nil && !strings.Contains(err.Error(), "another factory has taken the ticket over") {
					t.Error(err)
				}
			}
			if merged := x.pull(x.urls[0]).Merged; merged != c.merges {
				t.Errorf("merged %v", merged)
			}
			if c.merges {
				return
			}
			if n, m := x.count(reserve.WasLost), x.count("autonomy.merging"); n != 1 || m != 1 {
				t.Errorf("%d records of the loss and %d of a merge", n, m)
			}
		})
	}

	// Nobody can say whether it is ours, so nothing merges.
	x := newScene(t, "acme/app")
	x.env.Config.Routes[0].ReserveTickets = true
	earned(t, x, "acme/app")
	store, place := x.reservations(x.env.Data, 0)
	if _, err := store.Take(t.Context(), place, "new-0"); err != nil {
		t.Fatal(err)
	}
	tip := x.hub.Git("acme/app", "rev-parse", "refs/proofmill/tickets/new-0")
	x.hub.Git("acme/app", "config", "receive.hideRefs", "refs/proofmill")
	if err := x.look(Options{Merge: true}); err == nil || x.pull(x.urls[0]).Merged {
		t.Errorf("merged %v without a reservation: %v", x.pull(x.urls[0]).Merged, err)
	}
	if now := x.hub.Git("acme/app", "rev-parse", "refs/proofmill/tickets/new-0"); now != tip || x.count(reserve.WasLost) != 0 {
		t.Error("the refusal changed the reservation")
	}
}

func TestKeptWhileOpenAndGivenBackAtTheEnd(t *testing.T) {
	begin := func(t *testing.T) (x *scene, mine func() bool) {
		t.Helper()
		x = newScene(t, "acme/app")
		x.env.Config.Routes[0].ReserveTickets = true
		store, place := x.reservations(x.env.Data, 0)
		if _, err := store.Take(t.Context(), place, jobName); err != nil {
			t.Fatal(err)
		}
		if err := store.Opened(t.Context(), place, jobName); err != nil {
			t.Fatal(err)
		}
		return x, func() bool {
			t.Helper()
			st, err := store.State(place, jobName)
			if err != nil {
				t.Fatal(err)
			}
			message := x.hub.Git("acme/app", "log", "-1", "--format=%B", "refs/proofmill/tickets/"+jobName)
			if (message != jobName) != st.Mine() {
				t.Errorf("the server has %q, and the factory knows %+v", message, st)
			}
			return st.Mine()
		}
	}
	t.Run("merged", func(t *testing.T) {
		x, mine := begin(t)
		x.must()
		x.must()
		if !mine() {
			t.Fatal("given back while the request is open")
		}
		x.merge(x.urls[0])
		x.must()
		if mine() || x.issue().State != "closed" {
			t.Errorf("after the merge: ours %v, the ticket is %s", mine(), x.issue().State)
		}
		x.must()
		if n := x.count(reserve.GivenBack); n != 1 {
			t.Errorf("given back %d times", n)
		}
	})
	t.Run("closed without a merge", func(t *testing.T) {
		x, mine := begin(t)
		x.pull(x.urls[0]).State = "closed"
		x.must()
		if mine() {
			t.Error("nobody gave it back")
		}
	})
	t.Run("a run is at work", func(t *testing.T) {
		x, mine := begin(t)
		x.pull(x.urls[0]).State = "closed"
		x.add("gate.start", ports.Decision{Allow: true})
		x.must()
		if !mine() {
			t.Error("given back below a running job")
		}
	})
	t.Run("the project closes no ticket", func(t *testing.T) {
		x, mine := begin(t)
		no := false
		x.env.Config.Routes[0].CloseTicket = &no
		x.merge(x.urls[0])
		x.must()
		if mine() {
			t.Error("nobody gave it back")
		}
	})
	t.Run("the ticket is gone", func(t *testing.T) {
		x := newScene(t) // a job that stopped without a request
		x.request("acme/app", "other")
		x.env.Config.Routes[0].To.Repos = []string{"acme/app"}
		x.env.Config.Routes[0].ReserveTickets = true
		store, place := x.reservations(x.env.Data, 0)
		if _, err := store.Take(t.Context(), place, jobName); err != nil {
			t.Fatal(err)
		}
		x.add("gate.start", ports.Decision{Allow: true})
		x.add("job.failed", obj{"result": obj{"state": "failed", "reason": "x"}})
		x.must()
		if st, _ := store.State(place, jobName); !st.Mine() {
			t.Fatal("given back while the ticket is open")
		}
		x.issue().State = "closed"
		x.must()
		if st, err := store.State(place, jobName); err != nil || st.Mine() {
			t.Errorf("nobody gave it back: %+v, %v", st, err)
		}
	})
	t.Run("the request of the factory before", func(t *testing.T) {
		x := newScene(t, "acme/app")
		url := x.request("acme/app", "proofmill/T-9")
		x.env.Config.Routes[0].ReserveTickets = true
		store, place := x.reservations(x.env.Data, 0)
		if _, err := store.Take(t.Context(), place, "T-9"); err != nil {
			t.Fatal(err)
		}
		if err := store.Opened(t.Context(), place, "T-9"); err != nil {
			t.Fatal(err)
		}
		x.must()
		if st, _ := store.State(place, "T-9"); !st.Mine() {
			t.Fatal("given back while the request is open")
		}
		x.merge(url)
		x.must()
		if st, err := store.State(place, "T-9"); err != nil || st.Mine() {
			t.Errorf("nobody gave it back: %+v, %v", st, err)
		}
	})
}
