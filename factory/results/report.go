package results

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/audit"
)

// Few is the number of tickets below which a percentage says nothing.
const Few = 20

// Part is n of so many tickets.
type Part struct {
	N  int `json:"n"`
	Of int `json:"of"`
}

func (p *Part) add(yes bool) {
	if p.Of++; yes {
		p.N++
	}
}

func (p Part) String() string {
	if p.Of == 0 {
		return "not measured yet"
	}
	return Share(p.N, p.Of)
}

// Alone says how well the factory works without a person.
type Alone struct {
	FirstTry      Part `json:"first_try"`      // of all tickets
	WithoutPerson Part `json:"without_person"` // of the merged ones, like the next one
	Checked       Part `json:"checked"`
	StillGood     Part `json:"still_good"` // of those that were merged at least Proven ago
}

// Proven is how old a merge is before it can count as still good.
const Proven = 7 * 24 * time.Hour

// Report is the sum over the tickets that began in some days.
type Report struct {
	Days     int       `json:"days"`
	Since    time.Time `json:"since"`
	Project  string    `json:"project,omitempty"`
	Projects []string  `json:"projects"` // that have a ticket in these days

	Alone  Alone `json:"alone"`
	Sample Part  `json:"sample"` // of the samples that a person judged: those that were wrong

	Tickets   int     `json:"tickets"`
	Counts    []Count `json:"results"` // they add up to Tickets
	Requested int     `json:"requested"`
	Merged    int     `json:"merged"`
	Good      int     `json:"good"`

	How map[string]int `json:"how"` // how the tickets got their request; they add up to Requested

	ToRequest Middle `json:"start_to_request"`
	ToMerge   Middle `json:"request_to_merge"`

	Cost    Money  `json:"cost"`         // of all these tickets
	Landed  Money  `json:"cost_merged"`  // of those that were merged
	Wasted  Money  `json:"cost_stopped"` // of those that stopped or were closed
	Stopped []Stop `json:"stopped"`      // they add up to the tickets that stopped
	Roles   []Role `json:"roles"`        // by the time of each usage record, so also of older tickets; they can differ from Cost

	Today *Day `json:"today,omitempty"` // what Project used today, whenever its tickets began

	resumed []*Job // that went on after a kill, for Text; the JSON says it at each job
	byClass []*Job // with a request that waits because of its class, in the same way
}

// Day is what one project used on one day (UTC). It counts what limits.usd_per_project_day counts.
type Day struct {
	Date      string  `json:"date"`
	USD       float64 `json:"usd"`
	Estimated bool    `json:"estimated,omitempty"`
	Highest   bool    `json:"highest,omitempty"`

	guess float64
}

// Spent adds up the usage records of today that name the project.
func Spent(recs []audit.Record, now time.Time, project string) Day {
	d := Day{Date: now.UTC().Format(time.DateOnly)}
	for _, r := range recs {
		var s audit.ProjectSpend
		if r.Action != "usage" || !strings.HasPrefix(r.At, d.Date) || json.Unmarshal(r.Detail, &s) != nil || s.Project == "" || !strings.EqualFold(s.Project, project) {
			continue
		}
		u := s.Usage
		if d.USD += u.USD; u.Estimated {
			d.Estimated, d.guess = true, d.guess+u.USD
		}
		d.Highest = d.Highest || u.USD > 0 && !u.Measured && !u.Estimated
	}
	return d
}

type Count struct {
	Outcome Outcome `json:"result"`
	N       int     `json:"n"`
}

// Middle is the median of N times.
type Middle struct {
	N       int   `json:"n"`
	Seconds int64 `json:"seconds"`
}

func (m Middle) String() string {
	d := time.Duration(m.Seconds) * time.Second
	switch {
	case m.N == 0:
		return "not known"
	case d < time.Minute:
		return "less than a minute"
	case d < 2*time.Hour:
		return plural(int(d.Minutes()), "minute")
	case d < 48*time.Hour:
		return plural(int(d.Hours()), "hour")
	}
	return plural(int(d.Hours()/24), "day")
}

// Money is what some tickets cost.
type Money struct {
	N         int     `json:"n"` // tickets
	USD       float64 `json:"usd"`
	Estimated bool    `json:"estimated,omitempty"`
	Highest   bool    `json:"highest,omitempty"`

	guess float64 // the part of USD that is an estimate
}

func (m *Money) add(j *Job) {
	m.N, m.USD, m.guess = m.N+1, m.USD+j.USD, m.guess+j.guess
	m.Estimated, m.Highest = m.Estimated || j.Estimated, m.Highest || j.Highest
}

// text writes an amount with the mark of m.
func (m Money) text(usd float64) string {
	s := fmt.Sprintf("%.2f US dollars", usd)
	if mark := m.Mark(); mark != "" {
		s += " (" + mark + ")"
	}
	return s
}

// Each is the cost for one ticket.
func (m Money) Each() float64 {
	if m.N == 0 {
		return 0
	}
	return m.USD / float64(m.N)
}

// Mark says when the amount is no bill.
func (m Money) Mark() string {
	estimate := "estimate, not billed"
	if m.guess < m.USD-.005 {
		estimate = fmt.Sprintf("%.2f of it is an ", m.guess) + estimate
	}
	switch {
	case m.Estimated && m.Highest:
		return estimate + ", and in part the highest possible price"
	case m.Estimated:
		return estimate
	case m.Highest:
		return "in part the highest possible price, because a worker did not say what it used"
	}
	return ""
}

// Role is what one role used with one model.
type Role struct {
	Role      string  `json:"role"`
	Model     string  `json:"model"`    // empty when the log does not name it
	Calls     int     `json:"calls"`    // usage records
	NoPrice   int     `json:"no_price"` // those of them whose price is not known; USD is without them
	USD       float64 `json:"usd"`
	Estimated bool    `json:"estimated,omitempty"`
	Highest   bool    `json:"highest,omitempty"`

	guess float64 // the part of USD that is an estimate
}

func (o *Role) add(s spend) {
	o.Calls++
	u := s.Usage
	if u.USD <= 0 {
		if !u.Measured {
			o.NoPrice++
		}
		return
	}
	o.USD += u.USD
	if u.Estimated {
		o.Estimated, o.guess = true, o.guess+u.USD
	}
	o.Highest = o.Highest || !u.Measured && !u.Estimated
}

func (o Role) name() string {
	return Plain(cmp.Or(o.Role, "role not known")) + ", " + Plain(cmp.Or(o.Model, "model not known"))
}

func (o Role) String() string {
	calls := plural(o.Calls, "call") + ", "
	if o.NoPrice == o.Calls {
		return calls + "no price"
	}
	s := calls + Money{USD: o.USD, Estimated: o.Estimated, Highest: o.Highest, guess: o.guess}.text(o.USD)
	switch {
	case o.NoPrice == 1:
		s += ", 1 call has no price"
	case o.NoPrice > 1:
		s += fmt.Sprintf(", %d calls have no price", o.NoPrice)
	}
	return s
}

// Stop is one cause at one station.
type Stop struct {
	Cause
	Step   string `json:"step"`
	N      int    `json:"n"`
	Newest string `json:"newest"`
}

// Sum counts the tickets that began in the last days, of one project or, when it is empty, of all.
// Only Roles goes by the time of each usage record, whenever its ticket began.
func Sum(jobs []*Job, now time.Time, days int, project string) Report {
	r := Report{Days: days, Since: now.AddDate(0, 0, -days), Project: project, Projects: []string{}, Stopped: []Stop{}, Roles: roles(jobs, now.AddDate(0, 0, -days), project),
		How: map[string]int{First: 0, Repaired: 0, Recovered: 0, Restarted: 0, Red: 0}}
	n := map[Outcome]int{}
	var ready, landed []time.Duration
	for _, j := range jobs { // the newest first
		if j.Began.Before(r.Since) {
			continue
		}
		if !slices.Contains(r.Projects, j.Project) {
			r.Projects = append(r.Projects, j.Project)
		}
		if project != "" && !strings.EqualFold(project, j.Project) {
			continue
		}
		r.Tickets++
		r.Alone.FirstTry.add(j.How == First)
		if j.Sample != nil && j.Sample.Answer != "" {
			r.Sample.add(j.Sample.Answer == "wrong")
		}
		n[j.Outcome]++
		r.Cost.add(j)
		if j.Resumed != "" {
			r.resumed = append(r.resumed, j)
		}
		if len(j.ByClass) > 0 {
			r.byClass = append(r.byClass, j)
		}
		if j.How != "" {
			r.Requested++
			r.How[j.How]++
		}
		if !j.Requested.IsZero() {
			ready = append(ready, j.Requested.Sub(j.Began))
		}
		switch {
		case j.Outcome.Merged():
			r.Merged++
			r.Alone.WithoutPerson.add(j.alone())
			r.Alone.Checked.add(j.checked())
			if j.mergedFor(Proven, now) {
				r.Alone.StillGood.add(j.Outcome == Good)
			}
			r.Landed.add(j)
			if d := j.Merged.Sub(j.Requested); !j.Requested.IsZero() && !j.Merged.IsZero() {
				landed = append(landed, max(d, 0)) // the clock of the forge may be behind
			}
		case j.Outcome == Stopped:
			r.stop(j)
			r.Wasted.add(j)
		case j.Outcome == Closed:
			r.Wasted.add(j)
		}
	}
	for _, o := range Outcomes {
		r.Counts = append(r.Counts, Count{o, n[o]})
	}
	r.Good = n[Good]
	r.ToRequest, r.ToMerge = middle(ready), middle(landed)
	slices.Sort(r.Projects)
	slices.SortStableFunc(r.Stopped, func(a, b Stop) int {
		return cmp.Or(cmp.Compare(slices.Index(Groups, a.Group), slices.Index(Groups, b.Group)), cmp.Compare(b.N, a.N))
	})
	return r
}

// roles adds up the usage records since a time, for each pair of role and model.
func roles(jobs []*Job, since time.Time, project string) []Role {
	out := []Role{}
	for _, j := range jobs {
		if project != "" && !strings.EqualFold(project, j.Project) {
			continue
		}
		for _, s := range j.spends {
			if s.at.Before(since) {
				continue
			}
			i := slices.IndexFunc(out, func(o Role) bool { return o.Role == s.Role && o.Model == s.Model })
			if i < 0 {
				i, out = len(out), append(out, Role{Role: s.Role, Model: s.Model})
			}
			out[i].add(s)
		}
	}
	slices.SortFunc(out, func(a, b Role) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.Model, b.Model))
	})
	return out
}

func (r *Report) stop(j *Job) {
	i := slices.IndexFunc(r.Stopped, func(s Stop) bool { return s.Cause == *j.Cause && s.Step == j.Step })
	if i < 0 {
		i, r.Stopped = len(r.Stopped), append(r.Stopped, Stop{Cause: *j.Cause, Step: j.Step, Newest: j.Key})
	}
	r.Stopped[i].N++
}

func middle(d []time.Duration) Middle {
	if len(d) == 0 {
		return Middle{}
	}
	slices.Sort(d)
	m := d[len(d)/2]
	if len(d)%2 == 0 {
		m = (m + d[len(d)/2-1]) / 2
	}
	return Middle{len(d), int64(m.Seconds())}
}

// Share says how many of them n are: a count, and a percentage when there are enough of them.
func Share(n, all int) string {
	if all < Few {
		return fmt.Sprintf("%d of %d", n, all)
	}
	return fmt.Sprintf("%d of %d (%.0f %%)", n, all, 100*float64(n)/float64(all))
}

// Ways are the ways to a request, in order, with their words.
var Ways = []struct{ How, Text string }{
	{First, "at the first try"},
	{Repaired, "after the writer repaired its change"},
	{Recovered, "after a step was tried again"},
	{Restarted, "after a stop, in a later run"},
	{Red, "with checks that stayed red"},
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// Is reminds the reader of what the numbers are.
const Is = "This counts the work of the factory. It is no proof that a change is right."

// Text writes the report for a terminal.
func (r Report) Text(w io.Writer) {
	what := "all projects"
	if r.Project != "" {
		what = Plain(r.Project)
	}
	fmt.Fprintf(w, "Tickets that began in the last %d days, %s: %d\n%s\n", r.Days, what, r.Tickets, Is)
	if d := r.Today; d != nil {
		m := Money{USD: d.USD, Estimated: d.Estimated, Highest: d.Highest, guess: d.guess}
		fmt.Fprintf(w, "Used today, %s (UTC): %s\n", d.Date, m.text(d.USD))
	}
	line := func(name, value string) { fmt.Fprintf(w, "  %-44s %s\n", name, value) }
	perRole := func() {
		if len(r.Roles) == 0 {
			return
		}
		fmt.Fprintf(w, "\nModel calls of the last %d days, also for tickets that began before\n", r.Days)
		for _, o := range r.Roles {
			line(o.name(), o.String())
		}
	}
	if r.Tickets == 0 {
		perRole()
		return
	}
	fmt.Fprintln(w, "\nHow well the factory works alone")
	line("a request at the first try", r.Alone.FirstTry.String())
	line("merged without a person", r.Alone.WithoutPerson.String())
	line("checked after the merge", r.Alone.Checked.String())
	line("still good 7 days after the merge", r.Alone.StillGood.String())
	line("judged samples that were wrong", r.Sample.String())
	fmt.Fprintln(w, "\nHow far they came")
	line("got a request", Share(r.Requested, r.Tickets))
	line("were merged", Share(r.Merged, r.Tickets))
	line("are still good after the merge", Share(r.Good, r.Tickets))
	fmt.Fprintln(w, "\nWhat became of them")
	for _, c := range r.Counts {
		if c.N > 0 {
			line(c.Outcome.Text(), fmt.Sprint(c.N))
		}
	}
	if r.Requested > 0 {
		fmt.Fprintln(w, "\nHow they got the request")
		for _, x := range Ways {
			if n := r.How[x.How]; n > 0 {
				line(x.Text, Share(n, r.Requested))
			}
		}
	}
	if len(r.resumed) > 0 {
		fmt.Fprintln(w, "\nWent on after a restart")
		for i, j := range r.resumed {
			if i == Shown {
				fmt.Fprintf(w, "  and %d more, see proofmill results --json\n", len(r.resumed)-Shown)
				break
			}
			line(Plain(j.Key), "resumed at "+j.Resumed)
		}
	}
	r.classes(w)
	fmt.Fprintln(w, "\nTime and money")
	line("from start to request, median", r.ToRequest.String())
	line("from request to merge, median", r.ToMerge.String())
	if r.Landed.N > 0 {
		line("cost for each merged change", r.Landed.text(r.Landed.Each()))
	}
	line("cost of what stopped or was closed", r.Wasted.text(r.Wasted.USD))
	line("cost of all these tickets", r.Cost.text(r.Cost.USD))
	perRole()
	group := ""
	for _, s := range r.Stopped {
		if s.Group != group {
			group = s.Group
			fmt.Fprintf(w, "\nStopped: %s\n", group)
		}
		fmt.Fprintf(w, "  %d at %s: %s. Newest: %s\n     %s\n", s.N, s.Step, s.Text, Plain(s.Newest), s.Next)
	}
}

// classes writes the open requests that wait because of their class, at most Shown of them.
func (r Report) classes(w io.Writer) {
	n := 0
	for _, j := range r.byClass {
		for _, c := range j.ByClass {
			if n++; n == 1 {
				fmt.Fprintln(w, "\nWaits for a person because of its class")
			}
			if n <= Shown {
				fmt.Fprintf(w, "  %s: %s\n", strings.TrimSpace(Plain(j.Key)+" "+c.Request), c.Reason)
			}
		}
	}
	if n > Shown {
		fmt.Fprintf(w, "  and %d more, see proofmill results --json\n", n-Shown)
	}
}

// The verdicts about a setup, compared with the one before.

const (
	Better  = "better"
	Worse   = "worse"
	Unclear = "no clear difference"
	TooFew  = "too few jobs"
)

// Clear is how far apart two shares must be, in standard errors, before a difference is clear. Chance alone
// gets there about once in 100 comparisons.
const Clear = 2.58

// Versions is the report for each setup of the factory, the one with the oldest ticket first.
type Versions struct {
	Days     int       `json:"days"`
	Since    time.Time `json:"since"`
	Project  string    `json:"project,omitempty"`
	Tickets  int       `json:"tickets"`
	Versions []Version `json:"versions"` // their tickets add up to Tickets
	Note     string    `json:"note"`
}

// Version is what became of the tickets of one setup.
type Version struct {
	Setup   string       `json:"setup"` // empty when the log does not say it
	Began   time.Time    `json:"began"` // its first ticket
	Tickets int          `json:"tickets"`
	Ended   int          `json:"ended"` // tickets that got a request or ended; only they count for the verdict
	Alone   Alone        `json:"alone"`
	Cost    Money        `json:"cost"`
	Before  string       `json:"before,omitempty"`  // the setup that it is compared with
	Verdict string       `json:"verdict,omitempty"` // empty when there is nothing to compare it with
	Clear   []Difference `json:"clear,omitempty"`   // what the verdict comes from

	ended Alone // of the tickets in Ended
	prior int   // Ended of Before
}

// Difference is one of the four numbers that is clearly not what it was.
type Difference struct {
	Number string `json:"number"`
	Before Part   `json:"before"`
	Now    Part   `json:"now"`
	Worse  bool   `json:"worse"`
}

// numbers are the four numbers with their words.
func (a Alone) numbers() []struct {
	Name string
	Part
} {
	return []struct {
		Name string
		Part
	}{{"a request at the first try", a.FirstTry}, {"merged without a person", a.WithoutPerson},
		{"checked after the merge", a.Checked}, {"still good 7 days after the merge", a.StillGood}}
}

// apart says whether now is clearly higher (1) or lower (-1) than before, with a pooled test of two
// proportions, or neither (0).
func apart(before, now Part) int {
	if before.Of < Few || now.Of < Few {
		return 0
	}
	n, m := float64(before.Of), float64(now.Of)
	all := float64(before.N+now.N) / (n + m)
	wide := math.Sqrt(all * (1 - all) * (1/n + 1/m))
	if wide == 0 { // all of them or none, on both sides
		return 0
	}
	switch z := (float64(now.N)/m - float64(before.N)/n) / wide; {
	case z >= Clear:
		return 1
	case z <= -Clear:
		return -1
	}
	return 0
}

// compare gives v its verdict against the setup before it.
func (v *Version) compare(old Version) {
	v.Before, v.prior, v.Verdict = old.Setup, old.Ended, TooFew
	if v.Ended < Few || old.Ended < Few {
		return
	}
	v.Verdict = Unclear
	was := old.ended.numbers()
	for i, now := range v.ended.numbers() {
		side := apart(was[i].Part, now.Part)
		if side == 0 {
			continue
		}
		v.Clear = append(v.Clear, Difference{now.Name, was[i].Part, now.Part, side < 0})
		if side < 0 {
			v.Verdict = Worse
		} else if v.Verdict != Worse {
			v.Verdict = Better
		}
	}
}

// ByVersion counts like Sum, for each setup alone, and compares each one with the setup before it. The
// tickets without a recorded setup have a group of their own, which is compared with nothing.
func ByVersion(jobs []*Job, now time.Time, days int, project string) Versions {
	out := Versions{Days: days, Since: now.AddDate(0, 0, -days), Project: project, Versions: []Version{}, Note: Is}
	groups := map[string][]*Job{}
	for _, j := range jobs {
		if !j.Began.Before(out.Since) && (project == "" || strings.EqualFold(project, j.Project)) {
			groups[j.setup] = append(groups[j.setup], j)
		}
	}
	for setup, list := range groups {
		first := slices.MinFunc(list, func(a, b *Job) int { return a.Began.Compare(b.Began) })
		all := Sum(list, now, days, project)
		ended := Sum(slices.DeleteFunc(slices.Clone(list), func(j *Job) bool {
			return j.How == "" && (j.Outcome == Running || j.Outcome == Waiting)
		}), now, days, project)
		out.Tickets += all.Tickets
		out.Versions = append(out.Versions, Version{Setup: setup, Began: first.Began, Tickets: all.Tickets, Ended: ended.Tickets,
			Alone: all.Alone, Cost: all.Cost, ended: ended.Alone})
	}
	slices.SortFunc(out.Versions, func(a, b Version) int {
		return cmp.Or(a.Began.Compare(b.Began), cmp.Compare(a.Setup, b.Setup))
	})
	before := -1
	for i := range out.Versions {
		if out.Versions[i].Setup == "" {
			continue
		}
		if before >= 0 {
			out.Versions[i].compare(out.Versions[before])
		}
		before = i
	}
	return out
}

// Text writes one block for each setup.
func (r Versions) Text(w io.Writer) {
	what := "all projects"
	if r.Project != "" {
		what = Plain(r.Project)
	}
	fmt.Fprintf(w, "Tickets that began in the last %d days, %s, by version: %d\n%s\n", r.Days, what, r.Tickets, Is)
	line := func(name, value string) { fmt.Fprintf(w, "  %-44s %s\n", name, value) }
	for _, v := range r.Versions {
		name := "version not recorded"
		if v.Setup != "" {
			name = "version " + Plain(v.Setup)
		}
		fmt.Fprintf(w, "\n%s: %s, the first on %s\n", name, plural(v.Tickets, "ticket"), v.Began.UTC().Format(time.DateOnly))
		for _, n := range v.Alone.numbers() {
			line(n.Name, n.String())
		}
		line("cost of all these tickets", v.Cost.text(v.Cost.USD))
		line("cost for each ticket", v.Cost.text(v.Cost.Each()))
		if v.Verdict == "" {
			continue
		}
		verdict := v.Verdict
		if verdict == TooFew {
			verdict += fmt.Sprintf(": %d here and %d before got a request or ended, and each side needs %d", v.Ended, v.prior, Few)
		}
		line("compared with "+Plain(v.Before), verdict)
		for _, d := range v.Clear {
			way := "higher"
			if d.Worse {
				way = "lower"
			}
			fmt.Fprintf(w, "     clearly %s: %s, %s, before %s\n", way, d.Number, d.Now, d.Before)
		}
	}
}

// People writes what a run did with these jobs, what needs a person now, and which tickets wait.
func People(w io.Writer, jobs []*Job, mine []string, now time.Time) {
	defer waiting(w, jobs, now) // at the end, also when nothing else is to be said
	n, total := map[Outcome]int{}, 0
	for _, j := range jobs {
		if slices.Contains(mine, j.Key) {
			n[j.Outcome]++
			total++
		}
	}
	need := Need(jobs, now, Recent)
	if total == 0 && len(need) == 0 {
		return
	}
	var parts []string
	for _, o := range Outcomes {
		if n[o] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[o], o.Text()))
		}
	}
	if total > 0 {
		fmt.Fprintf(w, "\nThis run worked on %s: %s.\n", plural(total, "ticket"), strings.Join(parts, ", "))
	}
	if len(need) == 0 {
		fmt.Fprintln(w, "Nothing needs a person now.")
		return
	}
	fmt.Fprintln(w, "What needs a person now:")
	for i, j := range need {
		if i == Shown {
			fmt.Fprintf(w, "  and %d more, see proofmill results\n", len(need)-Shown)
			break
		}
		fmt.Fprintf(w, "  %s: %s\n     %s", Plain(j.Key), j.Line(), j.Next)
		if j.Link != "" {
			fmt.Fprint(w, " "+Plain(j.Link))
		}
		fmt.Fprintln(w)
	}
}

const (
	// Recent is how long a job that stopped is named among what needs a person.
	Recent = 30 * 24 * time.Hour
	// Shown is how many of them are named.
	Shown = 10
)

// Line says in one sentence where the job is.
func (j *Job) Line() string {
	switch {
	case j.Cause != nil:
		return "stopped at " + j.Step + ", because " + j.Cause.Text
	case j.Step != "" && j.Outcome == Waiting:
		return j.Outcome.Text() + " at " + j.Step
	}
	return j.Outcome.Text()
}

// Plain keeps text of others from moving the cursor or turning the direction of a terminal.
func Plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '\uFFFD'
		}
		return r
	}, s)
}
