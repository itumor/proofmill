package ledger

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRequestFiles(t *testing.T) {
	data := t.TempDir()
	open := func() *Ledger {
		t.Helper()
		l, err := Open(filepath.Join(data, "route"))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	// What an older version wrote.
	if err := os.WriteFile(l.requests(), []byte(`[{"Repo":"a/app","ID":"1","Where":"w"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := Request{Repo: "a/app", ID: "1", Where: "w"}
	q := Request{Repo: "a/app", ID: "2", Where: "w", Ticket: "T-2", URL: "https://forge.example/2", Files: []string{"a.go", "b/c.go"}}
	add := func(r Request, want bool) {
		t.Helper()
		if added, err := l.Opened(r); err != nil || added != want {
			t.Errorf("%+v: new is %v, want %v: %v", r, added, want, err)
		}
	}
	has := func(want ...Request) {
		t.Helper()
		if got, err := open().Requests(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v: %v", got, want, err)
		}
	}
	has(old)
	add(old, false)
	add(q, true)
	add(q, false)
	has(old, q)

	q.Files = []string{"a.go"} // a repair changed other files: still the same request
	add(q, false)
	has(old, q)

	n, err := l.Open(func(Request) bool { return true }, func(r Request) (bool, error) { return r.ID == "1", nil })
	if err != nil || n != 1 {
		t.Errorf("%d open requests: %v", n, err)
	}
	has(q)
}
