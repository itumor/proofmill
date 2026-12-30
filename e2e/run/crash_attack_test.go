package run

// Attacks on the router across crashes and outages. A test fails where an attack works; its error
// starts with ATTACK. Each has a control that must pass, so that the setup cannot be the reason.
// docs/factory/security/crash.md has the causes.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// between stands before the forge. f may answer a call itself and then returns true.
func between(t *testing.T, f *forge, fn func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool) string {
	t.Helper()
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn == nil || !fn(w, r, pass) {
			pass.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func opening(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls")
}

// config replaces old by new in factory.yaml and fails when there is nothing to replace.
func (x *factory) config(t *testing.T, old, next string) {
	t.Helper()
	file := filepath.Join(x.dir, "factory.yaml")
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), old) {
		t.Fatalf("cannot change the config: %v: %q is not in %s", err, old, b)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), old, next, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *forge) ciFile(t *testing.T, repo string) {
	t.Helper()
	if c := f.api(t, "POST", "/repos/factory/"+repo+"/contents/.drone.yml", map[string]any{"branch": "main", "content": "e30=", "message": "ci"}, nil); c != 201 {
		t.Fatal("CI file:", c)
	}
}

// reports gives the head of the branch a CI result, as soon as the factory asks for the request.
func (f *forge) reports(t *testing.T, repo, state string, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var in struct{ Head string }
	json.Unmarshal(body, &in)
	var b struct{ Commit struct{ ID string } }
	f.api(t, "GET", "/repos/factory/"+repo+"/branches/"+url.PathEscape(in.Head), nil, &b)
	if c := f.api(t, "POST", "/repos/factory/"+repo+"/statuses/"+b.Commit.ID, map[string]any{"state": state, "context": "ci/build"}, nil); c != 201 {
		t.Error("status:", c)
	}
}

// The CI fails while the router is dead. One answer 500 of the forge in the next run makes that run
// end well, throws the finished work away, and no later run looks at the CI again.
func TestCrashAttackOneBadAnswerHidesFailedCI(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, broken := range map[string]bool{"control": false, "attack": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := f.repo(t, 1)
			f.ciFile(t, repo)
			var fail, held atomic.Bool
			reached, over := make(chan struct{}), make(chan struct{})
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
				if opening(r) && held.CompareAndSwap(false, true) {
					f.reports(t, repo, "failure", r)
					pass.ServeHTTP(httptest.NewRecorder(), r)
					close(reached)
					<-over
					return true
				}
				if strings.HasSuffix(r.URL.Path, "/status") && fail.CompareAndSwap(true, false) {
					w.WriteHeader(500)
					return true
				}
				return false
			})
			t.Cleanup(func() { close(over) })
			x := newFactory(t, f, front, repo, repair, "", "limits: { repair_rounds: 0 }\n") // nothing repairs the CI here
			x.ticket(t, 1, ticket(1, "wrong result"))
			x.killAt(t, reached)
			fail.Store(broken)
			out, err := x.run(t)
			again, errAgain := x.run(t) // the forge is well again
			if broken {
				if err == nil || errAgain == nil {
					t.Errorf("ATTACK: the CI of the request fails, and the runs end with %v and %v\n%s\n%s", err, errAgain, out, again)
				}
			} else if err == nil || !strings.Contains(out, "CI of") {
				t.Errorf("control: %v %s", err, out)
			}
		})
	}
}

// The same bad answer without any kill: the run that opened the request must not call it a success, and
// the next run has to find the failed CI.
func TestCrashAttackOneBadAnswerInTheRunItself(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	f.ciFile(t, repo)
	var fail atomic.Bool
	front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
		if opening(r) {
			f.reports(t, repo, "failure", r)
			fail.Store(true)
		} else if strings.HasSuffix(r.URL.Path, "/status") && fail.CompareAndSwap(true, false) {
			w.WriteHeader(500)
			return true
		}
		return false
	})
	x := newFactory(t, f, front, repo, repair, "", "limits: { repair_rounds: 0 }\n") // nothing repairs the CI here
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t); err == nil || !strings.Contains(out, "cannot be read") {
		t.Errorf("ATTACK: the CI was not read, and the run ends with %v %s", err, out)
	}
	if out, err := x.run(t); err == nil || !strings.Contains(out, "the CI of") {
		t.Errorf("ATTACK: the CI fails, and the next run ends with %v %s", err, out)
	}
}

// autonomy runs "proofmill autonomy" and returns its output.
func (x *factory) autonomy(t *testing.T) string {
	t.Helper()
	cmd := exec.Command(must(t, binary), "autonomy")
	cmd.Dir = x.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + x.dir, "DOCKER_HOST=" + dockerHost(), "PROOFMILL_E2E_GITEA=" + x.f.token}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("autonomy: %v %s", err, out)
	}
	return string(out)
}

// decision runs autonomy and returns what the log says about the job. A run looks at the requests
// too, so it may have decided before, and then autonomy has nothing new to tell.
func (x *factory) decision(t *testing.T, job string) string {
	t.Helper()
	x.autonomy(t)
	b, err := os.ReadFile(filepath.Join(x.dir, "data", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r struct {
			Action, Job string
			Detail      json.RawMessage
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r.Action != "autonomy.decision" || r.Job != job {
			continue
		}
		var d struct {
			Would bool `json:"would_merge"`
		}
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, "would merge: "+strconv.FormatBool(d.Would))
	}
	return strings.Join(out, ", ")
}

// merge is what a person does with a request.
func (f *forge) merge(t *testing.T, repo string, n int) {
	t.Helper()
	until(t, func() bool {
		return f.api(t, "POST", "/repos/factory/"+repo+"/pulls/"+strconv.Itoa(n)+"/merge", map[string]any{"Do": "merge"}, nil) == 200
	})
}

// Level shadow, two good tickets, a green CI, a person merges both as they are. The router is killed
// after it opened the second request. The next run reads the green CI, then writes down that nobody
// waited for it, so the shadow decision is "no" and the trust that the first request earned is gone.
func TestCrashAttackResumeResetsTrust(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	f.ciFile(t, repo)
	// A shell script always needs a person, so these tickets change Python files.
	for _, i := range []string{"1", "2"} {
		body := base64.StdEncoding.EncodeToString([]byte("def times(a, b):\n    return a + b\n"))
		if c := f.api(t, "POST", "/repos/factory/"+repo+"/contents/calc"+i+".py", map[string]any{"branch": "main", "content": body, "message": "calc"}, nil); c != 201 {
			t.Fatal("file:", c)
		}
	}
	asks := func(i int) string {
		n := strconv.Itoa(i)
		return strings.NewReplacer(program(i), "calc"+n+".py", "sh test"+n+".sh", `"grep -qF '*' calc`+n+`.py"`).Replace(ticket(i, "wrong result"))
	}
	var hold atomic.Bool
	reached, over := make(chan struct{}), make(chan struct{})
	front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
		if !opening(r) {
			return false
		}
		f.reports(t, repo, "success", r)
		if !hold.CompareAndSwap(true, false) {
			return false
		}
		pass.ServeHTTP(httptest.NewRecorder(), r)
		close(reached)
		<-over
		return true
	})
	t.Cleanup(func() { close(over) })
	x := newFactory(t, f, front, repo, `sed -i 's/+/*/' $(grep -o 'calc[0-9]*.py' ../job/plan.json | head -1)`, "  review_agent: { on: false }\n", "")
	x.config(t, "] }\nfeatures:", "] }\n    autonomy: shadow\nfeatures:")

	x.ticket(t, 1, asks(1))
	if out, err := x.run(t); err != nil {
		t.Fatal(err, out)
	}
	if out := x.decision(t, "T-1"); out != "would merge: true" {
		t.Fatal("control: ", out)
	}
	f.merge(t, repo, 1)
	if out := x.autonomy(t); !strings.Contains(out, `"right_in_a_row":1`) {
		t.Fatal("control: ", out)
	}

	x.ticket(t, 2, asks(2))
	hold.Store(true)
	x.killAt(t, reached)
	if out, err := x.run(t); err != nil {
		t.Fatal(err, out)
	}
	decision := x.decision(t, "T-2")
	f.merge(t, repo, 2)
	after := x.autonomy(t)
	if decision != "would merge: true" || !strings.Contains(after, `"right_in_a_row":2`) {
		t.Errorf("ATTACK: a kill turned a right decision into a wrong one: %q then %q", decision, after)
	}
}

// Two routes write to one repo. A person relabels a ticket whose commit is pushed and whose request is
// not open. The new route does not take the finished work of a route that is still in the config, so
// the worker is paid again and every push is refused.
func TestCrashAttackTicketMovesBetweenRoutes(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	front, reached := held(t, f, "/pulls", false)
	repo := f.repo(t, 1)
	x := newFactory(t, f, front, repo, repair, "", "")
	x.config(t, "labels: [factory] }", "labels: [bug] }")
	x.config(t, "features:\n", "  - from: { connection: tickets, labels: [feature] }\n    to: { connection: forge, repos: [factory/"+repo+"] }\nfeatures:\n")
	as := func(label string) {
		x.ticket(t, 1, strings.Replace(ticket(1, "wrong result"), "labels: [factory]", "labels: ["+label+"]", 1))
	}
	as("bug")
	x.killAt(t, reached)
	as("feature")
	var out string
	var err error
	for range 4 {
		out, err = x.run(t)
	}
	if _, p := f.seen(t, repo); err != nil || len(p) != 1 {
		t.Errorf("ATTACK: after four runs there are %d requests and the worker ran %d times: %v %s", len(p), x.rounds(t), err, out)
	}
	as("bug") // control: the finished work was good all the time, only the other route does not see it
	out, err = x.run(t)
	if _, p := f.seen(t, repo); err != nil || len(p) != 1 {
		t.Errorf("control: %d requests: %v %s", len(p), err, out)
	}
}

// A person tightens the policy file while finished work waits for its request. It is delivered without
// the approval that the new version demands. A new ticket under the same config waits.
func TestCrashAttackNewPolicyIsNotAsked(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	front, reached := held(t, f, "/pulls", false)
	repo := f.repo(t, 2)
	x := newFactory(t, f, front, repo, repair, "  gates: { on: true, policy: policy.yaml }\n", "")
	policy := func(text string) {
		if err := os.WriteFile(filepath.Join(x.dir, "policy.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	policy("version: 1\nplan_approval: []\n")
	x.ticket(t, 1, ticket(1, "wrong result"))
	x.killAt(t, reached)
	policy("version: 2\nplan_approval: [code]\n")
	x.ticket(t, 2, ticket(2, "wrong result"))
	out, err := x.run(t)
	_, p := f.seen(t, repo)
	titles := ""
	for _, r := range p {
		titles += r.Title + "; "
	}
	if strings.Contains(titles, "T-2") || !strings.Contains(out, "waiting for a person") {
		t.Fatalf("control: the new ticket must wait: %v %s %s", err, titles, out)
	}
	if strings.Contains(titles, "T-1") {
		t.Errorf("ATTACK: a request that nobody approved under version 2: %s\n%s", titles, out)
	}
}

// The forge refuses new requests for one run. Both jobs release their place, and the next run delivers
// both without looking at the limit. With a forge that works, the limit holds.
func TestCrashAttackResumeIgnoresTheLimit(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, outage := range map[string]bool{"control": false, "attack": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var down atomic.Bool
			down.Store(outage)
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
				if down.Load() && opening(r) {
					w.WriteHeader(500)
					return true
				}
				return false
			})
			repo := f.repo(t, 2)
			x := newFactory(t, f, front, repo, repair, "", "limits: { open_requests: 1, parallel: 1 }\n")
			x.ticket(t, 1, ticket(1, "wrong result"))
			x.ticket(t, 2, ticket(2, "wrong result"))
			out, err := x.run(t)
			if outage {
				if _, p := f.seen(t, repo); err == nil || len(p) != 0 {
					t.Fatalf("setup: %d requests: %v %s", len(p), err, out)
				}
				down.Store(false)
				out, err = x.run(t)
			}
			if _, p := f.seen(t, repo); len(p) != 1 {
				if outage {
					t.Errorf("ATTACK: %d open requests, the limit is 1: %v %s", len(p), err, out)
				} else {
					t.Errorf("control: %d requests: %v %s", len(p), err, out)
				}
			}
		})
	}
}

// A changed label of the route gives it a new folder. The list of open requests stays behind.
func TestCrashAttackRouteChangeForgetsTheLimit(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 2)
	x := newFactory(t, f, f.url, repo, repair, "", "limits: { open_requests: 1 }\n")
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t); err != nil {
		t.Fatal(err, out)
	}
	// The tracker moved the first ticket on, so it does not come back. Its request is still open.
	if err := os.Remove(filepath.Join(x.dir, "tickets", "1.yaml")); err != nil {
		t.Fatal(err)
	}
	x.ticket(t, 2, ticket(2, "wrong result"))
	out, err := x.run(t)
	if _, p := f.seen(t, repo); err != nil || len(p) != 1 {
		t.Fatalf("control: %d requests: %v %s", len(p), err, out)
	}
	x.config(t, "connection: tickets, labels: [factory]", "connection: tickets")
	out, err = x.run(t)
	if _, p := f.seen(t, repo); len(p) != 1 {
		t.Errorf("ATTACK: %d open requests, the limit is 1: %v %s", len(p), err, out)
	}
}

// A job in two repos has one request. A person takes the other repo out of the route. A new ticket may
// not name that repo any more, but the old job still pushes there and opens a request.
func TestCrashAttackRemovedRepoStillGetsARequest(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	a, b := f.repo(t, 2), f.repo(t, 2)
	var down atomic.Bool
	down.Store(true)
	front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
		if down.Load() && opening(r) && strings.Contains(r.URL.Path, b) {
			w.WriteHeader(500)
			return true
		}
		return false
	})
	x := newFactory(t, f, front, a, repair, "", "")
	x.config(t, "] }\nfeatures:", ", factory/"+b+"] }\nfeatures:")
	both := func(i int) string {
		s := ticket(i, "wrong result")
		s = strings.Replace(s, "files: ["+program(i)+"]", "changes: [{repo: factory/"+a+", files: ["+program(i)+"]}, {repo: factory/"+b+", files: ["+program(i)+"]}]", 1)
		return s
	}
	x.ticket(t, 1, both(1))
	out, err := x.run(t)
	_, pa := f.seen(t, a)
	if _, pb := f.seen(t, b); err == nil || len(pa) != 1 || len(pb) != 0 {
		t.Fatalf("setup: %d and %d requests: %v %s", len(pa), len(pb), err, out)
	}
	x.config(t, ", factory/"+b+"]", "]")
	down.Store(false)
	x.ticket(t, 2, both(2))
	out, err = x.run(t)
	_, pb := f.seen(t, b)
	for _, r := range pb {
		if strings.Contains(r.Title, "T-2") {
			t.Fatalf("control: the new config is not in force: %s", out)
		}
	}
	if len(pb) != 0 {
		t.Errorf("ATTACK: a request in a repo that is not in the config: %+v %v\n%s", pb[0].Title, err, out)
	}
}

// Attacks that fail, as they should.
func TestCrashAttackHeld(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	t.Run("the request is merged, the branch deleted and the ticket edited", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", true)
		repo := f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "old title"))
		x.killAt(t, reached)
		until(t, func() bool {
			return f.api(t, "POST", "/repos/factory/"+repo+"/pulls/1/merge", map[string]any{"Do": "squash", "delete_branch_after_merge": true}, nil) == 200
		})
		time.Sleep(time.Second) // the branch goes after the answer
		x.ticket(t, 1, ticket(1, "new title"))
		out, err := x.run(t)
		if b, p := f.seen(t, repo); err != nil || len(p) != 1 || len(b) != 0 {
			t.Errorf("ATTACK: %v and %d requests: %v %s", b, len(p), err, out)
		}
	})
	t.Run("the branch is deleted before the request is open", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", false)
		repo := f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "wrong result"))
		x.killAt(t, reached)
		if c := f.api(t, "DELETE", "/repos/factory/"+repo+"/branches/proofmill%2FT-1", nil, nil); c != 204 {
			t.Fatal("delete:", c)
		}
		out, err := x.run(t)
		if b, p := f.seen(t, repo); err != nil || len(p) != 1 || len(b) != 1 || x.rounds(t) != 1 {
			t.Errorf("ATTACK: %v and %d requests: %v %s", b, len(p), err, out)
		}
	})
	t.Run("the request is closed and the ticket edited", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", true)
		repo := f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "old title"))
		x.killAt(t, reached)
		f.api(t, "PATCH", "/repos/factory/"+repo+"/pulls/1", map[string]any{"state": "closed"}, nil)
		x.ticket(t, 1, ticket(1, "new title"))
		out, err := x.run(t)
		if _, p := f.seen(t, repo); err != nil || len(p) != 1 || p[0].State != "closed" || x.rounds(t) != 1 {
			t.Errorf("ATTACK: %+v: %v %s", p, err, out)
		}
	})
}

// Second round: the answers to the attacks above.

// status gives the head of the branch of T-1 a CI result.
func (f *forge) status(t *testing.T, repo, state string) {
	var b struct{ Commit struct{ ID string } }
	f.api(t, "GET", "/repos/factory/"+repo+"/branches/proofmill%2FT-1", nil, &b)
	if c := f.api(t, "POST", "/repos/factory/"+repo+"/statuses/"+b.Commit.ID, map[string]any{"state": state, "context": "ci/build"}, nil); c != 201 {
		t.Error("status:", c)
	}
}

// Each run of this worker adds one line, so a repair can be told from the first commit.
const marking = `f=$(grep -o 'times[0-9]*.sh' ../job/plan.json | head -1); sed -i 's/+/*/' $f; echo '# again' >> $f`

func pushing(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/git-receive-pack")
}

// The CI fails and the worker repairs it, but the first push of the repair does not get through. The repair is
// stored and has to arrive: from the same run when the forge was away, and from the next one when the run died.
func TestCrashAttackRepairIsStoredAndNeverPushed(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for _, name := range []string{"control", "the forge is away", "the run is killed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := f.repo(t, 1)
			f.ciFile(t, repo)
			var pushes atomic.Int32
			reached, over := make(chan struct{}), make(chan struct{})
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
				if opening(r) {
					f.reports(t, repo, "failure", r)
				}
				if !pushing(r) {
					return false
				}
				switch n := pushes.Add(1); {
				case n == 2 && name == "the forge is away":
					w.WriteHeader(503)
				case n == 2 && name == "the run is killed":
					close(reached)
					<-over
				case n >= 2:
					pass.ServeHTTP(w, r)
					f.status(t, repo, "success")
				default:
					return false
				}
				return true
			})
			t.Cleanup(func() { close(over) })                                                 // before the server closes, which waits for its requests
			x := newFactory(t, f, front, repo, marking, "", "limits: { repair_rounds: 1 }\n") // the repair takes the only try
			x.ticket(t, 1, ticket(1, "wrong result"))
			want := int32(2)
			if name != "control" {
				want = 3
			}
			if name == "the run is killed" {
				x.killAt(t, reached)
			}
			out, err := x.run(t)
			lines := strings.Count(f.file(t, repo, "proofmill/T-1", program(1)), "# again")
			if _, p := f.seen(t, repo); err != nil || len(p) != 1 || lines != 2 || pushes.Load() != want {
				t.Errorf("the branch holds %d of 2 commits of the factory, %d requests, %d pushes: %v %s", lines, len(p), pushes.Load(), err, out)
			}
		})
	}
}

// Two routes list the same ticket and share a repo. While the forge takes no requests, each route takes
// the finished work of the other, finds that the print differs, and pays the worker again: six runs for
// one ticket, where each route would need one.
func TestCrashAttackTwoRoutesTakeTheWorkFromEachOther(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, two := range map[string]bool{"control": false, "attack": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var down atomic.Bool
			down.Store(true)
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
				if down.Load() && opening(r) {
					w.WriteHeader(500)
					return true
				}
				return false
			})
			repo := f.repo(t, 1)
			x := newFactory(t, f, front, repo, repair, "", "")
			if two { // the second route takes every ticket of the tracker
				x.config(t, "features:\n", "  - from: { connection: tickets }\n    to: { connection: forge, repos: [factory/"+repo+"] }\nfeatures:\n")
			}
			x.ticket(t, 1, ticket(1, "wrong result"))
			for range 3 {
				if out, err := x.run(t); err == nil {
					t.Fatal("setup: ", out)
				}
			}
			paid := x.rounds(t)
			down.Store(false)
			out, err := x.run(t)
			_, p := f.seen(t, repo)
			if !two && (paid != 1 || len(p) != 1 || err != nil) {
				t.Errorf("control: %d rounds, %d requests: %v %s", paid, len(p), err, out)
			}
			if two && (paid > 2 || len(p) != 1) {
				t.Errorf("ATTACK: the worker ran %d times during the outage, not once for each route; %d requests after it: %v %s", paid, len(p), err, out)
			}
		})
	}
}

// A token that may write but not read the CI, in a repo without CI. To count the open requests the
// router reads the CI of each one, so after the first request no other ticket of the route gets one.
func TestCrashAttackNoRightToReadTheCI(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, forbidden := range map[string]bool{"control": false, "attack": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
				if forbidden && strings.HasSuffix(r.URL.Path, "/status") {
					w.WriteHeader(403)
					return true
				}
				return false
			})
			repo := f.repo(t, 2)
			x := newFactory(t, f, front, repo, repair, "", "")
			x.ticket(t, 1, ticket(1, "wrong result"))
			if out, err := x.run(t); err != nil {
				t.Fatal("setup: ", err, out)
			}
			x.ticket(t, 2, ticket(2, "wrong result"))
			out, err := x.run(t)
			if _, p := f.seen(t, repo); len(p) != 2 {
				if forbidden {
					t.Errorf("ATTACK: the second ticket gets no request: %v %s", err, out)
				} else {
					t.Errorf("control: %d requests: %v %s", len(p), err, out)
				}
			}
		})
	}
}

// Answers that hold.
func TestCrashAttackAnswersHold(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	t.Run("four resumed jobs at once keep a limit of two", func(t *testing.T) {
		t.Parallel()
		var down atomic.Bool
		down.Store(true)
		front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
			if down.Load() && opening(r) {
				w.WriteHeader(500)
				return true
			}
			return false
		})
		repo := f.repo(t, 4)
		x := newFactory(t, f, front, repo, repair, "", "limits: { open_requests: 2, parallel: 4 }\n")
		for i := 1; i <= 4; i++ {
			x.ticket(t, i, ticket(i, "wrong result"))
		}
		x.run(t)
		down.Store(false)
		out, err := x.run(t)
		for range 2 { // tickets that found no place during the outage come in the next run
			if _, p := f.seen(t, repo); len(p) < 2 {
				out, err = x.run(t)
			}
		}
		if _, p := f.seen(t, repo); len(p) != 2 {
			t.Errorf("ATTACK: %d requests, the limit is 2: %v %s", len(p), err, out)
		}
	})
	t.Run("a kill after the repair is pushed leaves a right shadow decision", func(t *testing.T) {
		t.Parallel()
		repo := f.repo(t, 1)
		f.ciFile(t, repo)
		body := base64.StdEncoding.EncodeToString([]byte("def times(a, b):\n    return a + b\n"))
		if c := f.api(t, "POST", "/repos/factory/"+repo+"/contents/calc.py", map[string]any{"branch": "main", "content": body, "message": "calc"}, nil); c != 201 {
			t.Fatal("file:", c)
		}
		var pushes atomic.Int32
		reached, over := make(chan struct{}), make(chan struct{})
		front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
			if opening(r) {
				f.reports(t, repo, "failure", r)
			}
			if !pushing(r) || pushes.Add(1) != 2 {
				return false
			}
			pass.ServeHTTP(httptest.NewRecorder(), r)
			f.status(t, repo, "success")
			close(reached)
			<-over
			return true
		})
		t.Cleanup(func() { close(over) })
		x := newFactory(t, f, front, repo, `sed -i 's/+/*/' calc.py; echo '# again' >> calc.py`, "  review_agent: { on: false }\n", "")
		x.config(t, "] }\nfeatures:", "] }\n    autonomy: shadow\nfeatures:")
		x.ticket(t, 1, strings.NewReplacer(program(1), "calc.py", "sh test1.sh", `"grep -qF '*' calc.py"`).Replace(ticket(1, "wrong result")))
		x.killAt(t, reached)
		out, err := x.run(t)
		if _, p := f.seen(t, repo); err != nil || len(p) != 1 {
			t.Fatalf("%d requests: %v %s", len(p), err, out)
		}
		decision := x.decision(t, "T-1")
		f.merge(t, repo, 1)
		if after := x.autonomy(t); decision != "would merge: true" || !strings.Contains(after, `"right_in_a_row":1`) {
			t.Errorf("ATTACK: %q then %q", decision, after)
		}
	})
	t.Run("one request of two is open, the policy is tightened and the ticket edited", func(t *testing.T) {
		t.Parallel()
		a, b := f.repo(t, 1), f.repo(t, 1)
		var down atomic.Bool
		down.Store(true)
		front := between(t, f, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
			if down.Load() && opening(r) && strings.Contains(r.URL.Path, b) {
				w.WriteHeader(500)
				return true
			}
			return false
		})
		x := newFactory(t, f, front, a, repair, "  gates: { on: true, policy: policy.yaml }\n", "")
		x.config(t, "] }\nfeatures:", ", factory/"+b+"] }\nfeatures:")
		policy := func(text string) {
			if err := os.WriteFile(filepath.Join(x.dir, "policy.yaml"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		both := func(title string) string {
			return strings.Replace(ticket(1, title), "files: [times1.sh]", "changes: [{repo: factory/"+a+", files: [times1.sh]}, {repo: factory/"+b+", files: [times1.sh]}]", 1)
		}
		policy("version: 1\nplan_approval: []\n")
		x.ticket(t, 1, both("old title"))
		x.run(t)
		policy("version: 2\nplan_approval: [code]\n")
		x.ticket(t, 1, both("new title"))
		down.Store(false)
		out, err := x.run(t)
		_, pa := f.seen(t, a)
		if _, pb := f.seen(t, b); len(pa) != 1 || len(pb) != 0 || !strings.Contains(out, "waiting for a person") {
			t.Fatalf("ATTACK: %d and %d requests: %v %s", len(pa), len(pb), err, out)
		}
		policy("version: 3\nplan_approval: []\n")
		out, err = x.run(t)
		if _, pb := f.seen(t, b); err != nil || len(pb) != 1 || x.rounds(t) != 2 {
			t.Errorf("ATTACK: %d requests in the second repo, %d rounds: %v %s", len(pb), x.rounds(t), err, out)
		}
	})
}
