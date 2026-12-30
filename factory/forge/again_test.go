package forge

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func TestRerun(t *testing.T) {
	calls := 0
	done := func(code int) func(m) (int, any) { return func(m) (int, any) { calls++; return code, m{} } }
	runs := func(states ...string) m {
		var all []m
		for i, s := range states {
			all = append(all, m{"id": i + 1, "conclusion": s})
		}
		return m{"workflow_runs": all}
	}
	const gh, gl = "/repos/o/a/actions/runs", "/projects/o%2Fa"
	pipe := func(status string) m {
		return m{"GET " + gl + "/repository/commits/" + shaA: m{"id": shaA}, "GET " + gl: m{"default_branch": "main"},
			"GET " + gl + "/pipelines":          []m{{"id": 3, "sha": shaA, "ref": "main", "status": status}},
			"POST " + gl + "/pipelines/3/retry": done(201)}
	}
	for name, c := range map[string]struct {
		typ     string
		answers m
		calls   int
		never   bool // asking again is no use
		wrong   bool
	}{
		"github":             {"github", m{"GET " + gh: runs("success", "failure"), "POST " + gh + "/2/rerun-failed-jobs": done(201)}, 1, false, false},
		"github, an app":     {"github", m{"GET " + gh: runs()}, 0, true, true},
		"github, no right":   {"github", m{"GET " + gh: runs("failure"), "POST " + gh + "/1/rerun-failed-jobs": done(403)}, 1, true, true},
		"github, it is away": {"github", m{"GET " + gh: runs("failure"), "POST " + gh + "/1/rerun-failed-jobs": done(502)}, 1, false, true},
		"github, not ended":  {"github", m{"GET " + gh: runs("failure", ""), "POST " + gh + "/1/rerun-failed-jobs": done(201)}, 0, false, true},
		"gitlab":             {"gitlab", pipe("failed"), 1, false, false},
		"gitea has no way":   {"gitea", m{}, 0, true, true},
	} {
		calls = 0
		err := answers(t, c.typ, c.answers).Rerun(t.Context(), "o/a", shaA)
		if calls != c.calls || (err != nil) != c.wrong || errors.Is(err, ports.ErrNoRerun) != c.never {
			t.Errorf("%s: %d calls, %v", name, calls, err)
		}
	}
}

// GitHub keeps the logs on another server, which must not get the token.
func TestTheLogOfAJobComesWithoutTheToken(t *testing.T) {
	var got http.Header
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte("\ufeff2026-01-01T00:00:00.1Z --- FAIL: TestSum\n2026-01-01T00:00:00.2Z ##[error]exit code 1\n2026-01-01T00:00:00.3Z cleanup " + token))
	}))
	defer store.Close()
	to := store.URL + "/log"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/logs") {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Write([]byte(`{"check_runs":[{"id":5,"name":"test","status":"completed","conclusion":"failure","app":{"slug":"github-actions"}}]}`))
	}))
	defer api.Close()
	f := connect(t, "github", api.URL, token)
	f.http.Transport = store.Client().Transport
	log, err := f.CommitLog(t.Context(), "o/a", shaA)
	if err != nil || !strings.Contains(log, "job test:\n--- FAIL: TestSum\n##[error]exit code 1") || strings.Contains(log, "cleanup") {
		t.Errorf("%q %v", log, err)
	}
	if got == nil || got.Get("Authorization") != "" {
		t.Errorf("the storage got %v", got)
	}
	to, got = "http://127.0.0.1:1/log", nil // no address without TLS
	if log, _ := f.CommitLog(t.Context(), "o/a", shaA); strings.Contains(log, "TestSum") || !strings.Contains(log, "test: failure") {
		t.Errorf("%q", log)
	}
}
