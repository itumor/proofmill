package forge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/ports"
)

// playing plays a list of answers, and the last one again and again.
func playing(t *testing.T, list ...func(http.ResponseWriter, *http.Request)) (url string, calls *int) {
	t.Helper()
	calls = new(int)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := min(*calls, len(list)-1)
		*calls++
		list[i](w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL, calls
}

func say(code int, body string, header ...string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
}

const mayPush = `{"default_branch":"main","permissions":{"push":true}}`

// GitHub answers a rate limit with 403 or 429. A missing right is a 403 too, and waiting does not help there.
func TestGitHubRateLimitIsNotAMissingRight(t *testing.T) {
	for name, c := range map[string]struct {
		first func(http.ResponseWriter, *http.Request)
		works bool
	}{
		"secondary limit":  {say(403, `{"message":"You have exceeded a secondary rate limit"}`, "Retry-After", "0"), true},
		"primary limit":    {say(403, `{"message":"API rate limit exceeded"}`, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1"), true},
		"no right to read": {say(403, `{"message":"Resource not accessible"}`, "X-RateLimit-Remaining", "4999"), false},
	} {
		url, calls := playing(t, c.first, say(200, mayPush), say(200, `{"check_runs":[]}`))
		_, err := connect(t, "github", url, "tok-123").Base(t.Context(), "o/a")
		if (err == nil) != c.works || !c.works && *calls != 1 {
			t.Errorf("%s: %v after %d calls", name, err, *calls)
		}
	}
}

// GitHub writes the reason of a refusal below the message.
func TestARefusalNamesItsReason(t *testing.T) {
	url, _ := playing(t, say(422, `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom","message":"No commits between main and b"},{"field":"head","code":"invalid"}]}`))
	_, err := connect(t, "github", url, "tok-123").Open(t.Context(), ports.OpenIn{Repo: "o/a", Base: "main", Branch: "b", Title: "T"})
	if err == nil || !strings.Contains(err.Error(), "No commits between main and b") || !strings.Contains(err.Error(), "head invalid") {
		t.Error(err)
	}
}

// Fine-grained tokens cannot read check runs. Somebody has to hear that before the first job, not
// when a request is open and its CI cannot be read.
func TestATokenThatCannotReadChecksIsFoundAtOnce(t *testing.T) {
	url, _ := playing(t, say(200, mayPush), say(403, `{"message":"Resource not accessible by personal access token"}`))
	if _, err := connect(t, "github", url, "tok-123").Base(t.Context(), "o/a"); err == nil || !strings.Contains(err.Error(), "classic") {
		t.Error(err)
	}
	for name, last := range map[string]func(http.ResponseWriter, *http.Request){"no checks yet": say(200, `{"check_runs":[]}`), "empty repo": say(422, `{"message":"No commit found"}`)} {
		url, _ = playing(t, say(200, mayPush), last)
		if base, err := connect(t, "github", url, "tok-123").Base(t.Context(), "o/a"); err != nil || base != "main" {
			t.Error("control:", name, err)
		}
	}
}

// Somebody gave the repo another default branch, or the request another target. It is still the
// request of this ticket.
func TestFindSeesARequestForAnotherBase(t *testing.T) {
	for typ, answer := range map[string]string{
		"github": `[{"number":7,"html_url":"u","state":"closed","head":{"sha":"1","repo":{"full_name":"o/a"}}}]`,
		"gitlab": `[{"iid":7,"web_url":"u","state":"closed","sha":"1","source_project_id":1,"target_project_id":1}]`,
	} {
		url, _ := playing(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if strings.HasSuffix(r.URL.Path, "/7") { // the request itself
				w.Write([]byte(strings.Trim(answer, "[]")))
				return
			}
			if q.Get("page") != "1" || q.Get("base") == "main" || q.Get("target_branch") == "main" { // it went to master
				w.Write([]byte(`[]`))
				return
			}
			w.Write([]byte(answer))
		})
		if r, err := connect(t, typ, url, "tok-123").Find(t.Context(), "o/a", "main", "b"); err != nil || r.ID != "7" {
			t.Errorf("%s: %+v %v", typ, r, err)
		}
	}
}
