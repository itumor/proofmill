package run

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// holdWhen stands before the forge, which is the tracker here too. It holds the first request that
// matches for ever, before or after the server got it, so that the router can be killed there.
func holdWhen(t *testing.T, f *forge, step string, after bool) (front string, reached chan struct{}) {
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	match := regexp.MustCompile(step)
	first := make(chan struct{}, 1)
	first <- struct{}{}
	reached, over := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hold := false
		if step != "" && match.MatchString(r.Method+" "+r.URL.Path) {
			select {
			case <-first:
				hold = true
			default:
			}
		}
		if hold && after {
			pass.ServeHTTP(httptest.NewRecorder(), r)
		}
		if hold {
			close(reached)
			<-over
			return
		}
		pass.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(over) })
	return s.URL, reached
}

// issue makes a ticket with a plan for program i and returns its number.
func (f *forge) issue(t *testing.T, project, repo string, i int) int {
	t.Helper()
	var labels []struct {
		ID   int64
		Name string
	}
	f.api(t, "GET", "/repos/factory/"+project+"/labels", nil, &labels)
	if len(labels) == 0 {
		if c := f.api(t, "POST", "/repos/factory/"+project+"/labels", map[string]any{"name": "factory", "color": "#00aabb"}, nil); c != 201 {
			t.Fatal("label:", c)
		}
		f.api(t, "GET", "/repos/factory/"+project+"/labels", nil, &labels)
	}
	var made struct{ Number int }
	body := fmt.Sprintf("3 times 4 should be 12\n\nproofmill-plan:\n  scope: Multiply instead of add\n  risk_class: code\n  changes:\n    - { repo: factory/%s, files: [%s] }\n"+
		"  acceptance_checks:\n    - { name: unit test, command: sh test%d.sh }\n  expected_result: the test passes\n", repo, program(i), i)
	if c := f.api(t, "POST", "/repos/factory/"+project+"/issues", map[string]any{"title": fmt.Sprintf("Program %d is wrong", i), "body": body, "labels": []int64{labels[0].ID}}, &made); c != 201 {
		t.Fatal("issue:", c)
	}
	return made.Number
}

func (f *forge) labels(t *testing.T, project string, number int) (names []string) {
	t.Helper()
	var i struct{ Labels []struct{ Name string } }
	f.api(t, "GET", fmt.Sprintf("/repos/factory/%s/issues/%d", project, number), nil, &i)
	for _, l := range i.Labels {
		names = append(names, l.Name)
	}
	return names
}

// Tickets of a real tracker have numbers, and two projects both have a number 1. The router is killed
// at another moment each time. In the end every ticket has one request, no worker ran twice for
// finished work, and the places of open_requests are right.
func TestCrashWithNumberedTickets(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, c := range map[string]struct {
		step   string
		after  bool
		rounds int // finished rounds of all workers
	}{
		"no crash":                      {"", false, 3},
		"before the push":               {"POST .*/git-receive-pack$", false, 3},
		"after the push":                {"POST .*/git-receive-pack$", true, 3},
		"before the request":            {"POST .*/pulls$", false, 3},
		"after the request":             {"POST .*/pulls$", true, 3},
		"while the ticket moves on":     {"(POST|PUT|PATCH|DELETE) .*/issues/[0-9]+(/labels.*)?$", false, 3},
		"after the ticket has moved on": {"(POST|PUT|PATCH|DELETE) .*/issues/[0-9]+(/labels.*)?$", true, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front, reached := holdWhen(t, f, c.step, c.after)
			repo, other := f.repo(t, 3), f.repo(t, 0)
			one, two, far := f.issue(t, repo, repo, 1), f.issue(t, repo, repo, 2), f.issue(t, other, repo, 3)
			if one != 1 || far != 1 {
				t.Fatal("the test needs two tickets with the number 1:", one, two, far)
			}
			x := newFactory(t, f, front, repo, repair, "", "limits: { parallel: 1, open_requests: 2 }\n")
			text := fmt.Sprintf(`version: 1
connections:
  shop: { type: gitea, url: %q, token: %s, path: factory/%s }
  other: { type: gitea, url: %q, token: %s, path: factory/%s }
routes:
  - from: { connection: shop, labels: [factory] }
    to: { connection: shop, repos: [factory/%s] }
  - from: { connection: other, labels: [factory] }
    to: { connection: shop, repos: [factory/%s] }
features:
  sandbox: { on: true, provider: docker, image: %q, command: ["sh", "-c", %q] }
limits: { parallel: 1, open_requests: 2 }
`, front, "env:PROOFMILL_E2E_GITEA", repo, front, "env:PROOFMILL_E2E_GITEA", other, repo, repo, worker, repair)
			if err := os.WriteFile(filepath.Join(x.dir, "factory.yaml"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.step != "" {
				x.killAt(t, reached)
			}
			var log string
			for range 3 { // two places: the third ticket waits, however often the factory looks
				log, _ = x.run(t)
			}
			if b, p := f.seen(t, repo); len(b) != 2 || len(p) != 2 {
				t.Fatalf("want two requests, got %v and %d\n%s", b, len(p), log)
			}
			until(t, func() bool { // Gitea looks for conflicts first
				return f.api(t, "POST", "/repos/factory/"+repo+"/pulls/3/merge", map[string]any{"Do": "merge"}, nil) == 200
			})
			for range 2 {
				log, _ = x.run(t)
			}
			var merged struct{ Head struct{ Ref string } }
			f.api(t, "GET", "/repos/factory/"+repo+"/pulls/3", nil, &merged)
			b, p := f.seen(t, repo)
			slices.Sort(b)
			want := []string{"proofmill/factory-" + other + "-1", "proofmill/factory-" + repo + "-1", "proofmill/factory-" + repo + "-2"}
			slices.Sort(want)
			if !slices.Equal(b, want) || len(p) != 3 {
				t.Errorf("branches %v, want %v; %d requests\n%s", b, want, len(p), log)
			}
			if n := x.rounds(t); n != c.rounds {
				t.Errorf("the workers finished %d rounds, want %d", n, c.rounds)
			}
			if left, _ := os.ReadDir(filepath.Join(x.dir, "tmp")); len(left) != 0 {
				t.Error("a killed run left copies of the repos behind:", left)
			}
			stale, done := 0, 0
			for _, i := range []struct {
				project string
				number  int
			}{{repo, one}, {repo, two}, {other, far}} {
				l := f.labels(t, i.project, i.number)
				if slices.Contains(l, "factory") {
					stale++
				}
				state := "proofmill-review"
				if merged.Head.Ref == fmt.Sprintf("proofmill/factory-%s-%d", i.project, i.number) {
					state = "proofmill-done"
					done++
				}
				if !slices.Contains(l, state) {
					t.Errorf("%s#%d has the labels %v, want %s", i.project, i.number, l, state)
				}
			}
			// The new label goes on before the old one comes off. A kill between the two leaves both on that
			// ticket: it counts as in review, and the old label goes when the ticket is closed after the merge.
			if stale != 0 || done != 1 {
				t.Errorf("%d tickets still have the old label, and %d of 1 are done", stale, done)
			}
			for i := 1; i <= 3; i++ {
				branch := ""
				for _, w := range want {
					if w == fmt.Sprintf("proofmill/factory-%s-%d", repo, i) || i == 3 && strings.Contains(w, other) {
						branch = w
					}
				}
				if got := f.file(t, repo, branch, program(i)); !strings.Contains(got, "$1 * $2") {
					t.Errorf("%s does not hold its own change: %q", branch, got)
				}
			}
		})
	}
}
