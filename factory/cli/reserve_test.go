package cli

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/waittest"
)

// reserving is a factory with a ticket that it reserved, and a forge on this computer.
func reserving(t *testing.T, setting string) (x *scene, hub *stub.GitHub) {
	t.Helper()
	old := renewEvery
	renewEvery = 5 * time.Millisecond
	t.Cleanup(func() { renewEvery = old })
	hub = stub.NewGitHub(t)
	hub.Commit("a/two", "main", map[string]string{"a": "1"})
	text := strings.Replace(sound, `type: gitea, url: "http://127.0.0.1:1"`, `type: github, url: "`+hub.URL+`"`, 1)
	text = strings.Replace(text, "    pack: [go]\n", "    pack: [go]\n"+setting, 1)
	x = &scene{t: t, file: configured(t, text), data: t.TempDir()}
	t.Setenv("PROOFMILL_TEST_FORGE", hub.Token)
	c, err := x.load()
	if err != nil {
		t.Fatal(err)
	}
	env := ports.Env{Config: c, Route: c.Routes[0], Data: filepath.Join(x.data, c.Folder(0))}
	forge, err := router.Forge(env)
	if err != nil {
		t.Fatal(err)
	}
	store, err := reserve.Open(x.data, outgoing.New(env, nil), func(string, string, any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Take(t.Context(), router.PlaceOf(forge, "a/two"), "T-1"); err != nil {
		t.Fatal(err)
	}
	return x, hub
}

func TestReservationsAreRenewedBetweenRounds(t *testing.T) {
	x, hub := reserving(t, "    reserve_tickets: true\n")
	commits := func() string { return hub.Git("a/two", "rev-list", "--count", "refs/proofmill/tickets/T-1") }
	renewed := func(what string) {
		t.Helper()
		for range 2 {
			before := commits()
			waittest.Until(t, func() error {
				if commits() == before {
					return errors.New(what + ": no new commit")
				}
				return nil
			})
		}
	}
	c, err := x.load()
	if err != nil {
		t.Fatal(err)
	}
	inside, leave := make(chan bool, 1), make(chan bool)
	engine := func(ctx context.Context, _ []string, _, _ io.Writer) int {
		inside <- true
		select {
		case <-leave:
		case <-ctx.Done():
		}
		return 0
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	over := make(chan error, 1)
	go func() {
		over <- keep(ctx, c, x.load, x.data, audit.File(x.data), "test", "operator", engine, time.Hour)
	}()
	waittest.Receive(t, inside, "the first round")
	renewed("in a round")
	waittest.Send(t, leave, true, "the end of the round")
	waittest.Until(t, func() error {
		if w := control.Watching(x.data); w == nil || w.Working || w.Next.IsZero() {
			return errors.New("the round goes on")
		}
		return nil
	})
	renewed("between two rounds")
	if err := control.Stop(x.data, "otto", false); err != nil {
		t.Fatal(err)
	}
	renewed("while a person stopped the factory")
	cancel()
	if err := waittest.Receive(t, over, "the end of the factory"); err != nil {
		t.Error(err)
	}
	if last := commits(); last != commits() {
		t.Error("the renewal goes on after the end")
	}
	if n := x.count(reserve.WasLost); n != 0 {
		t.Errorf("%d reservations are lost", n)
	}
}

// One run without --watch renews too, and without the setting nobody asks the forge.
func TestASingleRunRenews(t *testing.T) {
	for setting, renews := range map[string]bool{"    reserve_tickets: true\n": true, "": false} {
		x, hub := reserving(t, setting)
		commits := func() string { return hub.Git("a/two", "rev-list", "--count", "refs/proofmill/tickets/T-1") }
		before := commits()
		c, err := x.load()
		if err != nil {
			t.Fatal(err)
		}
		engine := func(context.Context, []string, io.Writer, io.Writer) int {
			if renews {
				waittest.Until(t, func() error {
					if commits() == before {
						return errors.New("no new commit")
					}
					return nil
				})
			}
			return 0
		}
		if err := jobs(t.Context(), c, x.load, x.data, audit.File(x.data), "test", "operator", engine); err != nil {
			t.Error(err)
		}
		if !renews && commits() != before {
			t.Error("without the setting a ref was touched")
		}
	}
}
