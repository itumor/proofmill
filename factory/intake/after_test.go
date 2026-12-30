package intake

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func TestAfterFindsATrackerTicketByKey(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			var in ports.Finder = b.open(t)
			before := b.calls()
			for _, key := range []string{b.key, strings.ToLower(b.key), strings.ToUpper(b.key)} {
				got, err := in.FindTicket(t.Context(), key)
				if err != nil || got.Key != b.key || got.Closed || len(got.Labels) == 0 {
					t.Errorf("%s: %+v %v", key, got, err)
				}
			}
			stem := b.key[:len(b.key)-1]
			for _, key := range []string{stem + "8", stem, "7", "other-app-7", "x", "", stem + "7/../8"} {
				if got, err := in.FindTicket(t.Context(), key); !errors.Is(err, ports.ErrNotFound) {
					t.Errorf("%q: %+v %v", key, got, err)
				}
			}
			b.set("", "", "", true)
			if got, err := in.FindTicket(t.Context(), b.key); err != nil || !got.Closed {
				t.Errorf("closed: %+v %v", got, err)
			}
			if b.calls() != before {
				t.Error("a look wrote to the tracker")
			}
		})
	}
}

// A tracker that refuses the token did not say that there is no such ticket.
func TestAfterTellsARefusalFromAnUnknownKey(t *testing.T) {
	for name, b := range boards(t) {
		if name == "gitlab" || name == "gitea" {
			continue // these stubs take any token
		}
		tr := b.open(t)
		tr.token = "wrong"
		if got, err := tr.FindTicket(t.Context(), b.key); err == nil || errors.Is(err, ports.ErrNotFound) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestAfterFindsATicketFileByKey(t *testing.T) {
	dir := t.TempDir()
	for file, text := range map[string]string{
		"a.yaml": "{key: T-1, title: one, author: ann, labels: [factory, 'after:T-2']}",
		"b.yaml": "{key: T-2, title: two, author: ann, labels: [other]}", // the route does not take it
		"c.yaml": "{key: t-2, title: three, author: ann}",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": {Type: "file", Path: dir}}}}
	e.Route.From.Connection, e.Route.From.Labels = "c", []string{"factory"}
	made, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	in := made.(ports.Finder)
	for key, want := range map[string]string{"T-1": "T-1", "t-1": "T-1", "T-2": "T-2", "t-2": "t-2"} { // the exact key goes first
		if got, err := in.FindTicket(t.Context(), key); err != nil || got.Key != want || got.Closed {
			t.Errorf("%s: %+v %v", key, got, err)
		}
	}
	if got, _ := in.FindTicket(t.Context(), "T-1"); !slices.Contains(got.Labels, "after:T-2") {
		t.Errorf("labels %q", got.Labels)
	}
	if got, err := in.FindTicket(t.Context(), "T-3"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("%+v %v", got, err)
	}
	if f := made.(*files); len(f.tickets) != 1 {
		t.Errorf("the route takes %d tickets", len(f.tickets))
	}
}
