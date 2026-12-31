package order

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
)

// asks is a ticket that has its plan in this run and asks whether it may start.
func (s *story) asks(n int, files string, labels ...string) *story {
	s.add(n, "gate.start", `{"allow":true}`)
	return s.add(n, "plan", fmt.Sprintf(`{"plan":{"risk_class":"code","changes":[{"repo":"a/app","files":%s}]},"ticket":{"key":%q,"labels":%s}}`,
		quoted(strings.Fields(files)), key(n), quoted(labels)))
}

// may is the answer for ticket n after so long. An empty want means that it may start.
func (s *story) may(t *testing.T, after time.Duration, n int, files, want string, labels ...string) *Start {
	t.Helper()
	var areas []string
	for _, f := range strings.Fields(files) {
		areas = append(areas, "a/app:"+f)
	}
	got, err := MayStart(s.recs, settings(4), s.now().Add(after), key(n), labels, areas)
	if err != nil {
		t.Fatal(err)
	}
	if got.Reason() != want {
		t.Errorf("ticket %d: %q, wanted %q", n, got.Reason(), want)
	}
	return got
}

func TestOrchestrateMayStart(t *testing.T) {
	const page = "waits for a-app-1: both change page.html"

	t.Run("one after the other", func(t *testing.T) {
		s := new(story).asks(1, "page.html a.go").asks(2, "page.html b.go").asks(3, "c.go")
		s.may(t, 0, 2, "page.html b.go", page) // 1 is older, and asks too
		s.may(t, 0, 3, "c.go", "")
		s.may(t, 0, 1, "page.html a.go", "")
		s.add(1, "gate.plan", `{"allow":true}`)
		s.may(t, time.Hour, 2, "page.html b.go", page) // however long it works
		s.opened(1)
		s.may(t, 100*time.Hour, 2, "page.html b.go", page)
		s.ends(1, "merged")
		s.may(t, 0, 2, "page.html b.go", "")
	})

	t.Run("it stopped", func(t *testing.T) {
		for name, end := range map[string]func(*story){
			"failed":  func(s *story) { s.add(1, "job.failed", `{"result":{"reason":"x"}}`) },
			"refused": func(s *story) { s.add(1, "job.refused", `{"result":{"reason":"x"}}`) },
			"closed":  func(s *story) { s.opened(1).ends(1, "closed") },
			"gone":    func(s *story) { s.add(1, "job.failed", `{"result":{"reason":"issue reached terminal state"}}`) },
		} {
			s := new(story).asks(1, "page.html").add(1, "gate.plan", `{"allow":true}`).asks(2, "page.html b.go")
			end(s)
			if s.may(t, 0, 2, "page.html b.go", ""); t.Failed() {
				t.Fatal(name)
			}
			note := map[bool]string{true: "was closed without a merge", false: "failed"}[name == "closed" || name == "gone"]
			got := s.may(t, 100*time.Hour, 2, "page.html b.go", "waits for a-app-1: label after:A-APP-1, which "+note+", and only its merge ends this", "after:A-APP-1")
			if !got.Person {
				t.Errorf("%s: nobody is told", name)
			}
		}
	})

	t.Run("a ticket that never starts", func(t *testing.T) {
		s := new(story).plan(1, "page.html").plan(2, "page.html b.go")
		s.may(t, 0, 2, "page.html b.go", page)
		s.may(t, Patience, 2, "page.html b.go", "")
		// It was held until now, so it gets the time once more, and not longer.
		s = new(story).plan(3, "page.html").works(3).opened(3).plan(1, "page.html").plan(2, "page.html b.go")
		for range 60 {
			s.add(9, "usage", `{}`)
		}
		s.ends(3, "merged")
		s.may(t, 0, 2, "page.html b.go", page)
		s.may(t, Patience, 2, "page.html b.go", "")
	})

	t.Run("who holds nobody", func(t *testing.T) {
		s := new(story).asks(1, "page.html").add(1, "approval.wanted", `{}`).plan(3, "page.html", "after:a-app-9").
			add(4, "gate.start", `{"allow":true}`).plan(5, "page.html", "after:a-app-5")
		s.may(t, 0, 2, "page.html b.go", "")
	})

	t.Run("labels", func(t *testing.T) {
		s := new(story).asks(1, "a.go").plan(2, "b.go", "after:a-app-1")
		if got := s.may(t, 100*time.Hour, 2, "b.go", "waits for a-app-1: label after:a-app-1", "after:a-app-1"); got.Person {
			t.Error("the other one is under way, so nobody has to do anything")
		}
		s.may(t, 0, 2, "b.go", "") // somebody took the label away
		if got := s.may(t, 0, 2, "b.go", "waits for a-app-9: label after:a-app-9, unknown: the log has no such ticket", "after:a-app-9"); !got.Person {
			t.Error("nobody is told")
		}
		if got := s.may(t, 0, 2, "b.go", "a-app-2 waits for itself, so take its after: label away", "after:a-app-2"); !got.Person {
			t.Error("nobody is told")
		}
	})

	t.Run("its own request is open", func(t *testing.T) {
		s := new(story).asks(1, "page.html").works(1).asks(2, "page.html").works(2).opened(2)
		s.may(t, 0, 2, "page.html", "")
		s.ends(2, "closed").asks(2, "page.html") // and somebody put the ticket back
		s.may(t, 0, 2, "page.html", page)
	})

	t.Run("a merge after the plan", func(t *testing.T) {
		changed := func(s *story, n int, files ...string) *story {
			return s.works(n).add(n, "round", `{"repo":"a/app","files":`+quoted(files)+`}`).
				add(n, "round", `{"repo":"a/app","files":["never.go"],"refused":"x"}`).opened(n).ends(n, "merged")
		}
		s := changed(new(story).plan(1, "pkg/"), 1, "pkg/old.go").asks(2, "pkg/old.go pkg/a.go README.md docs/ never.go")
		check := func(want string) {
			t.Helper()
			if got := s.may(t, 0, 2, "pkg/old.go pkg/a.go README.md docs/ never.go", "").Outdated(); got != want {
				t.Errorf("%q, wanted %q", got, want)
			}
		}
		check("") // merged before
		changed(s.plan(3, "pkg/"), 3, "pkg/b.go")
		check("") // the plan of 3 has the folder, but its change has another file
		changed(s.plan(4, "pkg/ README.md"), 4, "pkg/a.go", "README.md", "docs/x.md")
		check("the merge of a-app-4 changed pkg/a.go, README.md and docs/x.md")
		s.add(2, "replan", `{"outdated":true}`)
		check("the merge of a-app-4 changed pkg/a.go, README.md and docs/x.md") // the new plan is not there yet
		s.add(2, "plan", `{"plan":{"changes":[{"repo":"a/app","files":["pkg/a.go"]}]}}`)
		check("")
	})
}

func TestOrchestrateIsNamedByTheCommand(t *testing.T) {
	s := four()
	c := settings(4)
	c.Routes = append(slices.Clone(c.Routes), config.Route{Name: "Other"})
	c.Routes[0].Orchestrate = true
	o, err := Make(s.recs, c, s.now())
	if err != nil {
		t.Fatal(err)
	}
	if text := o.String(); !strings.HasSuffix(text, "\nJobs start in this order in: Shop.\n") || strings.Contains(text, "changes no start") {
		t.Error(text)
	}
}
