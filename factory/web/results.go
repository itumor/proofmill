package web

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
)

var resultFuncs = template.FuncMap{"list": func(v ...any) []any { return v }, "after": aftermath, "sign": func(state string) mark { return mark{State: state} }}

// share is one line of a table: how many of all, with the length of its bar.
type share struct {
	Name, Text string
	Percent    int
}

func shareOf(name string, n, all int) share {
	x := share{Name: name, Text: results.Share(n, all)}
	if all > 0 {
		x.Percent = 100 * n / all
	}
	return x
}

func (s *server) results(v *visit) {
	days := 30
	for _, n := range []int{7, 90} {
		if v.r.FormValue("days") == fmt.Sprint(n) {
			days = n
		}
	}
	now := time.Now()
	jobs := results.Of(v.recs, s.config(), now)
	r := results.Sum(jobs, now, days, v.r.FormValue("project"))
	if !slices.ContainsFunc(r.Projects, func(p string) bool { return strings.EqualFold(p, r.Project) }) { // such as the project of an old link
		r = results.Sum(jobs, now, days, "")
	}
	far := []share{shareOf("Started", r.Tickets, r.Tickets), shareOf("Got a request", r.Requested, r.Tickets),
		shareOf("Merged", r.Merged, r.Tickets), shareOf("Still good after the merge", r.Good, r.Tickets)}
	var ways []share
	for _, w := range results.Ways {
		ways = append(ways, shareOf(w.Text, r.How[w.How], r.Requested))
	}
	type group struct {
		Name  string
		Stops []results.Stop
	}
	var groups []group
	for _, x := range r.Stopped { // they come group by group
		if len(groups) == 0 || groups[len(groups)-1].Name != x.Group {
			groups = append(groups, group{Name: x.Group})
		}
		g := &groups[len(groups)-1]
		g.Stops = append(g.Stops, x)
	}
	samples, more := waitingSamples(jobs, r.Project)
	judges := v.may(ports.AuthRequest{Action: "cancel"}).Allow
	s.show(v, "results", fmt.Sprintf("Results of the last %d days", days), map[string]any{"R": r, "Is": results.Is, "Few": results.Few, "Periods": []int{7, 30, 90},
		"Far": far, "Ways": ways, "Groups": groups, "Samples": samples, "SamplesMore": more, "Kinds": autonomy.Kinds, "MayJudge": judges, "Ask": judges && len(samples) > 0})
}

// needed is how many jobs the first page names as waiting for a person.
const needed = 5

// need puts the jobs that need a person, and those that did only a part of their ticket, into the data of the first page.
func (s *server) need(v *visit, data map[string]any) {
	now := time.Now()
	jobs := results.Of(v.recs, s.config(), now)
	all := results.Need(jobs, now, results.Recent)
	data["Need"], data["NeedMore"] = all[:min(len(all), needed)], max(len(all)-needed, 0)
	why := make(map[string]results.Outcome, len(all))
	for _, j := range all {
		why[j.Key] = j.Outcome
	}
	data["Why"] = why
	parts := results.Parts(jobs, now, results.Recent)
	data["Parts"], data["PartsMore"] = parts[:min(len(parts), needed)], max(len(parts)-needed, 0)
	partly := map[string]bool{} // also the old ones, for their rows
	for _, j := range jobs {
		partly[j.Key] = j.Remaining != ""
	}
	data["Partly"] = partly
}

// fate puts what became of one job into the data of its page.
func (s *server) fate(v *visit, key string, data map[string]any) {
	j := s.fateOf(v, key)
	if j == nil {
		return
	}
	data["Fate"] = j
	data["MayUndo"] = undoable(j) && v.may(ports.AuthRequest{Action: "start"}).Allow
}

func (s *server) fateOf(v *visit, key string) *results.Job {
	jobs := results.Of(v.recs, s.config(), time.Now())
	if i := slices.IndexFunc(jobs, func(j *results.Job) bool { return j.Key == key }); i >= 0 {
		return jobs[i]
	}
	return nil
}

// undoable says whether the page offers to draft a revert: the change broke something, and no draft is open.
func undoable(j *results.Job) bool { return j != nil && j.Outcome == results.Broke && j.Revert == "" }

// draftRevert makes the draft that takes a change back, because a person asks. It never merges it.
func (s *server) draftRevert(v *visit) {
	key := v.r.PostFormValue("job")
	if !s.undoing.TryLock() {
		s.say(v.w, http.StatusConflict, "The factory drafts a revert already. Look at the job again in a minute.")
		return
	}
	defer s.undoing.Unlock()
	recs, err := s.log.Records() // the one before may have drafted it just now
	if err != nil {
		s.fail(v.w, err)
		return
	}
	v.recs = recs
	if !undoable(s.fateOf(v, key)) {
		s.say(v.w, http.StatusConflict, "This job has nothing to take back, or a draft is open already.")
		return
	}
	ctx, stop := context.WithTimeout(s.life, 5*time.Minute) // it goes on when the person leaves the page
	defer stop()
	e := s.current()
	e.Actor, e.Role = v.who.ID, v.who.Role
	if _, err := s.undo(ctx, e, key, false); err != nil {
		text := clean(err)
		if kind := patch.FindSecret([]byte(text), nil); kind != "" {
			text = "the reason is withheld, because it contains a " + kind
		}
		fmt.Fprintln(os.Stderr, "panel: revert:", text)
		s.say(v.w, http.StatusBadGateway, "The revert is not drafted: "+text)
		return
	}
	http.Redirect(v.w, v.r, "/job?key="+url.QueryEscape(key), http.StatusSeeOther)
}

// after is a look at the target branch in the words of the page.
type after struct {
	results.Check
	Sign, Text string
	Ticket     string // the address of the ticket that repairs the branch
}

// aftermath lists what is known about the target branch after the merge of a job.
func aftermath(j *results.Job) (out []after) {
	if j == nil || !j.Outcome.Merged() {
		return nil
	}
	for _, c := range j.After {
		x := after{Check: c}
		switch c.State {
		case "healthy":
			x.Sign, x.Text = "passed", "Good, the checks passed"
		case "broken":
			x.Sign, x.Text = "failed", "Broken"
		case "unclear":
			x.Sign, x.Text = "waiting", "Not known"
		default:
			x.Text = "Not checked"
		}
		out = append(out, x)
	}
	if j.Healing {
		out = append(out, after{Check: results.Check{Reason: j.Note}, Sign: "now", Text: "Under repair", Ticket: j.Repair})
	}
	if len(out) == 0 && j.Note != "" {
		out = append(out, after{Check: results.Check{Reason: j.Note}, Sign: "", Text: "Not checked"})
		if time.Since(j.Merged) < afterwards.Watched {
			out[0].Sign, out[0].Text = "now", "Waiting"
		}
	}
	return out
}
