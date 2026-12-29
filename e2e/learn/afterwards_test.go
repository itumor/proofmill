package learn

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// release is a running service that always serves what is on main. It is broken while a file on
// main contains the word "defect".
func release(t *testing.T, s *server, repo, file string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if strings.Contains(s.file(t, repo, file, "main"), "defect") {
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func after(repo, targets string) string {
	return "  after_merge: { on: true, settle_minutes: 0, targets: { " + repo + ": [" + targets + "] } }\n"
}

const planted = fix + `; echo '# defect that no check finds' >> times.sh`

// opened runs the job and returns its request.
func opened(t *testing.T, j *job, repo string) pull {
	t.Helper()
	j.must(t, "run")
	p := j.s.pulls(t, repo)
	if len(p) != 1 {
		t.Fatalf("want one request, got %+v", p)
	}
	return p[0]
}

func TestBrokenReleaseLeadsToARevert(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	for _, style := range []string{"merge", "squash", "rebase", "fast-forward-only"} {
		t.Run(style, func(t *testing.T) {
			t.Parallel()
			repo := s.repo(t, "broken", app)
			before := s.file(t, repo, "times.sh", "main")
			j := newJob(t, []string{repo}, ticket, planted, "", after(repo, "{ kind: http, ref: '"+release(t, s, repo, "times.sh")+"' }"))
			p := opened(t, j, repo)
			if out := j.must(t, "after-merge"); !strings.Contains(out, "not merged") || len(s.pulls(t, repo)) != 1 {
				t.Fatal("before the merge:", out)
			}
			s.merge(t, repo, p, style)
			out := j.must(t, "after-merge")
			all := s.pulls(t, repo)
			if !strings.Contains(out, `"state":"broken"`) || len(all) != 2 {
				t.Fatalf("want a revert request: %s %+v", out, all)
			}
			r := all[1]
			if !r.Draft || r.State != "open" || r.Merged || !strings.Contains(r.Title, "Revert T-1") || !strings.Contains(r.Body, "500") || !strings.Contains(r.Body, p.URL) {
				t.Errorf("the revert: %+v", r)
			}
			if strings.Contains(r.Body, "Infrastructure") {
				t.Error("a shell script is no infrastructure")
			}
			if s.file(t, repo, "times.sh", "main") == before {
				t.Error("main changed without a person")
			}
			// Looking again, from a timer for example, opens nothing new.
			j.must(t, "after-merge")
			j.must(t, "undo", "T-1")
			if n := len(s.pulls(t, repo)); n != 2 {
				t.Errorf("%d requests after a second look", n)
			}
			// The revert does what it says once a person merges it.
			s.merge(t, repo, r, "merge")
			if s.file(t, repo, "times.sh", "main") != before {
				t.Error("the revert does not bring back the old file")
			}
		})
	}
}

func TestHealthyReleaseIsLeftAlone(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "healthy", app)
	j := newJob(t, []string{repo}, ticket, fix, "", after(repo, "{ kind: http, ref: '"+release(t, s, repo, "times.sh")+"' }"))
	s.merge(t, repo, opened(t, j, repo), "merge")
	if out := j.must(t, "after-merge"); !strings.Contains(out, `"state":"healthy"`) {
		t.Error(out)
	}
	if n := len(s.pulls(t, repo)); n != 1 {
		t.Errorf("%d requests", n)
	}
}

func TestMainPipeline(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "pipeline", app)
	j := newJob(t, []string{repo}, ticket, fix, "", after(repo, "{ kind: pipeline, ref: main }"))
	commit := s.merge(t, repo, opened(t, j, repo), "merge")
	set := func(state string) {
		if c := s.api(t, "POST", "/repos/"+repo+"/statuses/"+commit, map[string]string{"state": state, "context": "main"}, nil); c != 201 {
			t.Fatalf("status of %q: %d, main is at %v", commit, c, s.branches(t, repo))
		}
	}
	// No answer is no evidence, so nothing is reverted.
	if out := j.must(t, "after-merge"); !strings.Contains(out, `"state":"pending"`) || len(s.pulls(t, repo)) != 1 {
		t.Fatal(out)
	}
	set("pending")
	if out := j.must(t, "after-merge"); !strings.Contains(out, `"state":"pending"`) || len(s.pulls(t, repo)) != 1 {
		t.Fatal(out)
	}
	set("failure")
	if out := j.must(t, "after-merge"); !strings.Contains(out, `"state":"broken"`) || len(s.pulls(t, repo)) != 2 {
		t.Fatal(out)
	}
}

func TestInfrastructureNeedsANewPlan(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "infra", map[string]string{"main.tf": "# size = 1\n", "test.sh": "grep -q 'size = 2' main.tf\n"})
	j := newJob(t, []string{repo}, strings.ReplaceAll(ticket, "times.sh]", "main.tf]"), "echo '# size = 2, with a defect' > main.tf", "",
		after(repo, "{ kind: http, ref: '"+release(t, s, repo, "main.tf")+"' }"))
	s.merge(t, repo, opened(t, j, repo), "merge")
	j.must(t, "after-merge")
	all := s.pulls(t, repo)
	if len(all) != 2 || !strings.Contains(all[1].Body, "make a new plan") || !strings.Contains(all[1].Body, "let a person read and approve") {
		t.Errorf("%+v", all)
	}
}

func TestAfterMergeSwitches(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "switch", app)
	target := "{ kind: http, ref: '" + release(t, s, repo, "times.sh") + "' }"
	j := newJob(t, []string{repo}, ticket, planted, "", strings.Replace(after(repo, target), "on: true", "on: false", 1))
	s.merge(t, repo, opened(t, j, repo), "merge")
	j.refused(t, "after_merge is off", "after-merge")
	config := readFile(t, j.dir+"/factory.yaml")
	write(t, j.dir+"/factory.yaml", strings.Replace(config, "after_merge: { on: false", "after_merge: { on: true", 1))
	j.refused(t, "role viewer may not cancel", "--role", "viewer", "after-merge")
	if n := len(s.pulls(t, repo)); n != 1 {
		t.Fatalf("%d requests although it is off or forbidden", n)
	}
	// Control: the same release does lead to a revert once the feature is on and allowed.
	j.must(t, "after-merge")
	if n := len(s.pulls(t, repo)); n != 2 {
		t.Errorf("%d requests", n)
	}
}
