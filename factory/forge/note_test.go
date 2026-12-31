package forge

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func TestNoteOnARequest(t *testing.T) {
	var _ ports.Noter = &Forge{}
	for typ, address := range map[string]string{
		"github": "/repos/o/a/issues/7/comments",
		"gitea":  "/repos/o/a/issues/7/comments",
		"gitlab": "/projects/o%2Fa/merge_requests/7/notes",
	} {
		t.Run(typ, func(t *testing.T) {
			there := []m{{"id": 1, "body": "hello"}}
			code, reads := http.StatusCreated, 0
			f := answers(t, typ, m{
				"GET " + address: func(page string) any {
					if reads++; typ != "gitea" && page != "1" { // Gitea does not know pages, and gives all of them each time
						return []m{}
					}
					return there
				},
				"POST " + address: func(in m) (int, any) {
					if code == http.StatusCreated {
						there = append(there, m{"id": 2, "body": strings.ReplaceAll(in["body"].(string), "\n", "\r\n")})
					}
					return code, m{}
				},
			})
			for range 2 { // the second call finds the comment of the first one
				if err := f.Note(t.Context(), "o/a", "7", "one\ntwo\n"); err != nil {
					t.Fatal(err)
				}
			}
			if len(there) != 2 || there[1]["body"] != "one\r\ntwo\r\n" {
				t.Errorf("the comments are %q", there)
			}
			if typ == "gitea" && reads != 2 {
				t.Errorf("%d reads", reads)
			}
			if err := f.Note(t.Context(), "o/a", "7", "another"); err != nil || len(there) != 3 {
				t.Errorf("control: another comment: %v, %q", err, there)
			}
			code = http.StatusForbidden
			if err := f.Note(t.Context(), "o/a", "7", "a third"); err == nil || !strings.Contains(err.Error(), "403") {
				t.Errorf("a forge that says no: %v", err)
			}
			if err := f.Note(t.Context(), "o/a", "8", "x"); !errors.Is(err, ports.ErrNotFound) {
				t.Errorf("no such request: %v", err)
			}
			if err := f.Note(t.Context(), "o/a", "7/../8", "x"); err == nil || !strings.Contains(err.Error(), "not the number") {
				t.Errorf("no number: %v", err)
			}
		})
	}
}
