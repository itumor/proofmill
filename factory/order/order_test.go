package order

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

var begin = time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)

func settings(parallel float64) *config.Config {
	r := config.Route{Name: "Shop"}
	r.From.Connection, r.To.Connection, r.To.Repos = "gh", "gh", []string{"a/app"}
	return &config.Config{Connections: map[string]config.Connection{"gh": {Type: "github", Path: "a/app"}},
		Routes: []config.Route{r}, Limits: map[string]float64{"parallel": parallel}}
}

// story is a log in which each record is one minute younger than the one before.
type story struct{ recs []audit.Record }

func (s *story) now() time.Time { return begin.Add(time.Duration(len(s.recs)) * time.Minute) }

func (s *story) add(n int, action, detail string) *story {
	s.recs = append(s.recs, audit.Record{At: s.now().Format(time.RFC3339Nano), Job: key(n), Action: action, Detail: json.RawMessage(detail)})
	return s
}

func key(n int) string { return fmt.Sprint("a-app-", n) }

func address(n int) string { return fmt.Sprint("https://forge.example/a/app/pull/", n) }

func quoted(list []string) string {
	b, _ := json.Marshal(append([]string{}, list...))
	return string(b)
}

// plan is a ticket whose plan is there and which did not start. files are separated by blanks.
func (s *story) plan(n int, files string, labels ...string) *story {
	s.add(n, "plan", fmt.Sprintf(`{"plan":{"risk_class":"code","changes":[{"repo":"a/app","files":%s}]},"ticket":{"key":%q,"labels":%s}}`,
		quoted(strings.Fields(files)), key(n), quoted(labels)))
	return s.add(n, "job.waiting", `{"result":{"reason":"limit open_requests is 10"}}`)
}

func (s *story) works(n int) *story {
	return s.add(n, "gate.start", `{"allow":true}`).add(n, "gate.plan", `{"allow":true}`)
}

func (s *story) opened(n int) *story {
	return s.add(n, "job.opened", fmt.Sprintf(`{"result":{"requests":[%q]}}`, address(n)))
}

func (s *story) ends(n int, state string) *story {
	at := ""
	if state == "merged" {
		at = s.now().Format(time.RFC3339Nano)
	} else {
		at = "0001-01-01T00:00:00Z"
	}
	return s.add(n, "request.state", fmt.Sprintf(`{"repo":"a/app","url":%q,"state":%q,"merged_at":%q}`, address(n), state, at))
}

func (s *story) order(t *testing.T, parallel float64) *Order {
	t.Helper()
	o, err := Make(s.recs, settings(parallel), s.now())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func keys(list []Ticket) (out []string) {
	for _, t := range list {
		out = append(out, t.Key)
	}
	return out
}

func next(t *testing.T, o *Order, want ...int) {
	t.Helper()
	var all []string
	for _, n := range want {
		all = append(all, key(n))
	}
	if got := keys(o.Next); !slices.Equal(got, all) {
		t.Errorf("next is %v, wanted %v\n%s", got, all, o)
	}
}

func says(t *testing.T, o fmt.Stringer, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(o.String(), "  "+l+"\n") {
			t.Errorf("no line %q in\n%s", l, o)
		}
	}
}

func silent(t *testing.T, o fmt.Stringer, words ...string) {
	t.Helper()
	for _, w := range words {
		if strings.Contains(o.String(), w) {
			t.Errorf("%q is in\n%s", w, o)
		}
	}
}

func four() *story {
	return new(story).plan(1, "page.html config.go").plan(2, "page.html ways.go", "after:A-APP-1").plan(3, "page.html style.css").plan(4, "cli/report.go")
}

func TestFourTickets(t *testing.T) {
	s := four()
	o := s.order(t, 4)
	next(t, o, 1, 4)
	says(t, o, "a-app-2 waits for a-app-1: label after:A-APP-1 (person)", "a-app-3 waits for a-app-1: both change page.html (files)",
		"a-app-2 and a-app-3: both change page.html (files)")

	s.works(1).works(4)
	o = s.order(t, 4)
	next(t, o)
	says(t, o, "a-app-1 works", "a-app-4 works", "a-app-3 waits for a-app-1: both change page.html (files)")

	s.opened(1) // an open request is no merge
	o = s.order(t, 4)
	next(t, o)
	says(t, o, "a-app-1 has an open request", "a-app-2 waits for a-app-1: label after:A-APP-1 (person)")

	s.ends(1, "merged")
	o = s.order(t, 4)
	next(t, o, 2) // as large as #3, and older
	says(t, o, "a-app-3 waits for a-app-2: both change page.html (files)")
	silent(t, o, "waits for a-app-1")

	s.works(2).opened(2).ends(2, "merged")
	next(t, s.order(t, 4), 3)
}

func TestFailedOrClosedTicket(t *testing.T) {
	for name, c := range map[string]struct {
		end  func(*story)
		note string
	}{
		"failed": {func(s *story) { s.add(1, "job.failed", `{"result":{"reason":"the check failed"}}`) }, "failed"},
		"closed": {func(s *story) { s.opened(1).ends(1, "closed") }, "was closed without a merge"},
	} {
		s := four().works(1)
		next(t, s.order(t, 4), 4) // control: it holds both while it works
		c.end(s)
		o := s.order(t, 4)
		next(t, o, 4, 3) // 4 has the smaller plan
		says(t, o, "a-app-2 waits for a-app-1: label after:A-APP-1, which "+c.note+", and only its merge ends this (person)")
		if t.Failed() {
			t.Fatal(name)
		}
	}
	// The job failed after it opened its request, so its files are still taken.
	s := four().works(1).add(1, "job.failed", `{"result":{"reason":"the CI is red","requests":["`+address(1)+`"]}}`)
	o := s.order(t, 4)
	next(t, o, 4)
	says(t, o, "a-app-1 has an open request", "a-app-3 waits for a-app-1: both change page.html (files)")
}

func TestCircles(t *testing.T) {
	s := new(story).plan(1, "a.go", "after:a-app-2").plan(2, "b.go", "after:a-app-3").plan(3, "c.go", "after:a-app-1").
		plan(4, "d.go", "after:a-app-3").plan(5, "e.go").plan(6, "f.go", "after:a-app-6")
	o := s.order(t, 4)
	next(t, o, 5)
	const all = "a-app-1, a-app-2 and a-app-3 wait for each other in a circle, so take one of their after: labels away (person)"
	says(t, o, "a-app-1 waits for a person: "+all, "a-app-2 waits for a person: "+all, "a-app-3 waits for a person: "+all,
		"a-app-4 waits for a-app-3: label after:a-app-3 (person)", "a-app-6 waits for a person: a-app-6 waits for itself, so take its after: label away (person)")
	silent(t, o, "a-app-4 waits for a person")

	// The router did not let them begin, so the log has their labels only in the reason.
	wait := func(s *story, n, other int) {
		s.add(n, "job.waiting", fmt.Sprintf(`{"after":true,"result":{"reason":"waits for %s"}}`, key(other)))
	}
	s = new(story)
	wait(s, 1, 2)
	wait(s, 2, 3)
	wait(s, 3, 1)
	says(t, s.order(t, 4), "a-app-2 waits for a person: "+all, "a-app-2: no plan yet")

	// 1 needs 3, 3 needs 2, and 1 and 2 share a file. 1 is older and smaller, but it cannot go before 2.
	s = new(story).plan(1, "page.html", "after:a-app-3").plan(2, "page.html b.go").plan(3, "c.go", "after:a-app-2").plan(4, "d.go")
	o = s.order(t, 4)
	next(t, o, 2, 4)
	silent(t, o, "circle", "either order")
}

func TestPriority(t *testing.T) {
	// 5 is needed by three, two of them through 6. 2 has the smallest plan. 3 is older than 4.
	s := new(story).plan(1, "a1 a2 a3").plan(3, "c1 c2").plan(4, "d1 d2").plan(2, "b1").plan(5, "e1 e2 e3 e4").
		plan(6, "f1", "after:a-app-5").plan(7, "g1", "after:a-app-6").plan(8, "h1", "after:a-app-6")
	o := s.order(t, 9)
	next(t, o, 5, 2, 3, 4, 1)
	if o.Next[0].NeededBy != 3 {
		t.Errorf("needed by %d", o.Next[0].NeededBy)
	}

	for _, n := range []int{11, 12, 13, 14} {
		s.plan(n, fmt.Sprint("x", n)).works(n).opened(n).ends(n, "merged")
	}
	next(t, s.order(t, 9), 5, 2, 3, 4, 1) // control: four times are not enough

	// 9 came after all of these, so nobody passed it over. 6 was not ready, so it was not passed over either.
	s.plan(9, "i1").plan(15, "x15").works(15).opened(15).ends(15, "merged")
	s.plan(10, "j1")
	o = s.order(t, 9)
	next(t, o, 5, 2, 3, 4, 1, 9, 10) // the old ones were all passed over, and among them the usual order counts
	if o.Next[4].Passed != 5 || o.Next[5].Passed != 1 || o.Next[6].Passed != 0 || o.Waiting[0].Passed != 0 {
		t.Errorf("%+v %+v", o.Next, o.Waiting)
	}

	// A held file is no pass: 2 could not start while 1 had its request open.
	s = new(story).plan(1, "p").works(1).opened(1).plan(2, "p q")
	for n := 11; n < 17; n++ {
		s.plan(n, fmt.Sprint("x", n)).works(n)
	}
	if o := s.order(t, 9); len(o.Waiting) != 1 || o.Waiting[0].Passed != 0 {
		t.Errorf("%+v", o.Waiting)
	}
}

func TestTwentyIndependentTickets(t *testing.T) {
	s := new(story)
	for n := 1; n <= 20; n++ {
		s.plan(n, fmt.Sprintf("f%d.go CHANGELOG.md", n)) // a single Markdown file holds nobody
	}
	o := s.order(t, 6)
	next(t, o, 1, 2, 3, 4, 5, 6)
	if len(o.Ready) != 14 || len(o.Waiting)+len(o.Pairs) != 0 {
		t.Errorf("%s", o)
	}
	s.works(1).works(2).opened(2) // a request that is open takes no place
	next(t, s.order(t, 6), 3, 4, 5, 6, 7)
}

func TestSharedFilesHoldNobody(t *testing.T) {
	s := new(story).plan(1, "schema.json a.go").plan(2, "schema.json b.go")
	next(t, s.order(t, 4), 1) // control
	c := settings(4)
	c.Features = map[string]config.Feature{"scheduler": {Settings: map[string]any{"shared": []any{"schema.json"}}}}
	o, err := Make(s.recs, c, s.now())
	if err != nil {
		t.Fatal(err)
	}
	next(t, o, 1, 2)
	c.Features["scheduler"].Settings["shared"] = "schema.json"
	if _, err := Make(s.recs, c, s.now()); err == nil {
		t.Error("a wrong setting was taken")
	}
}

func TestAPersonHasToAnswer(t *testing.T) {
	s := new(story).plan(1, "a.go").add(1, "approval.wanted", `{}`).plan(2, "a.go b.go")
	s.add(3, "job.refused", `{"after":true,"result":{"reason":"refused: a-app-3 and a-app-4 wait for each other"}}`)
	o := s.order(t, 4)
	next(t, o, 2) // a plan that nobody approved holds no files
	says(t, o, "a-app-1 waits for a person: the plan has to be approved (person)",
		"a-app-3 waits for a person: refused: a-app-3 and a-app-4 wait for each other (person)")
	s.add(1, "approval.answer", `{"approve":true,"by":"otto"}`)
	next(t, s.order(t, 4), 1)
}

func TestARunThatWasCutOffGoesOn(t *testing.T) {
	s := new(story).plan(1, "a.go").works(1)
	o, err := Make(s.recs, settings(4), s.now().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	next(t, o, 1)
	next(t, s.order(t, 4)) // control: it still works
}

func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		var b []byte
		if !d.IsDir() {
			if b, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		out[path] = fmt.Sprintf("%s %s %x", i.Mode(), i.ModTime(), sha256.Sum256(b))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCommandChangesNothing(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	s := four().plan(5, "odd\x1bc\u202e.go").plan(6, "odd\x1bc\u202e.go", "after:a-app-99")
	s.add(7, "gate.start", `{"allow":true}`).add(7, "job.waiting", `{"result":{"reason":"limit open_requests is 10"}}`)
	s.plan(8, "odd\x1bc\u202e.go z.go")
	for _, r := range s.recs {
		if _, err := log.Append("factory", r.Action, r.Job, r.Detail); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "leases.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	e := command.Env{Config: settings(4), Data: dir}
	print := func(args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if err := run(&b, e, args, time.Now()); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := print()
	for _, want := range []string{
		"  a-app-3 waits for a-app-1: both change page.html (files)\n", "  a-app-2 waits for a-app-1: label after:A-APP-1 (person)\n",
		"  a-app-6 waits for a-app-99: label after:a-app-99, unknown: the log has no such ticket (person)\n",
		"  a-app-8 waits for a-app-5: both change odd\uFFFDc\uFFFD.go (files)\n",
		"  a-app-7: no plan yet\nThis only informs. It changes no start.\n", // the last ticket
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if past := print("--past"); !strings.Contains(past, "Tickets with a plan: 7. With a merge conflict: 0") {
		t.Error(past)
	}
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Errorf("%q", out)
	}
	if after := files(t, dir); !maps.Equal(before, after) {
		t.Errorf("the data folder was\n%v\nand is\n%v", before, after)
	}
	var b bytes.Buffer
	if run(&b, e, []string{"-past", "now"}, time.Now()) == nil || run(&b, command.Env{Config: e.Config, Data: t.TempDir()}, nil, time.Now()) == nil || b.Len() > 0 {
		t.Error("an unknown word or a missing log was taken")
	}
}

func (s *story) conflict(n int, files ...string) *story {
	detail := fmt.Sprintf(`{"repo":"a/app","url":%q}`, address(n))
	if len(files) > 0 {
		detail = fmt.Sprintf(`{"repo":"a/app","url":%q,"files":%s}`, address(n), quoted(files))
	}
	return s.add(n, "conflict.found", detail)
}

func TestPast(t *testing.T) {
	s := new(story)
	s.plan(9, "page.html").works(9).opened(9).ends(9, "merged") // before all others, so it explains nothing
	s.plan(1, "page.html a.go").plan(2, "page.html b.go").plan(3, "c.go CHANGELOG.md").plan(4, "d.go CHANGELOG.md").
		plan(5, "e.go", "after:a-app-6").plan(6, "f.go")
	for n := 1; n <= 6; n++ {
		s.works(n)
	}
	for n := 1; n <= 6; n++ {
		s.opened(n)
	}
	s.ends(1, "merged").conflict(2, "page.html") // the order keeps the two apart
	s.add(2, "conflict.solved", `{}`)
	s.conflict(2, "page.html")                      // nothing was merged since then, so somebody else did it
	s.ends(3, "merged").conflict(4, "CHANGELOG.md") // a document holds nobody
	s.ends(6, "merged").conflict(5, "f.go")         // the label names the other one
	s.plan(7, "g.go a.go").works(7).opened(7).plan(8, "g.go").works(8).opened(8).ends(8, "merged").conflict(7)

	p, err := Look(s.recs, settings(4), s.now())
	if err != nil {
		t.Fatal(err)
	}
	if p.Planned != 9 || p.Tickets != 4 || p.Conflicts != 5 || p.Apart != 2 || p.Avoided != 3 {
		t.Errorf("%+v", p)
	}
	says(t, p, "a-app-2: avoided, one after the other with a-app-1: both change page.html (files)",
		"a-app-2: not known, no merged ticket has page.html in its plan",
		"a-app-4: not avoided, a-app-3 changed CHANGELOG.md too, and nothing in the two plans keeps them apart",
		"a-app-5: avoided, one after the other with a-app-6: an after: label (person)",
		"a-app-7: avoided, one after the other with a-app-8: both change g.go (files)")
	if !strings.Contains(p.String(), "kept apart 2 of these 4 tickets, and avoided 3 of the 5 conflicts") {
		t.Error(p)
	}
}
