package web

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/quota"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/trace"
)

func (s *server) show(v *visit, page, title string, data map[string]any) {
	data["Title"], data["Page"], data["Who"] = title, page, v.who
	data["Unsafe"] = policy.Warning(s.config())
	s.mu.Lock()
	data["Broken"] = s.broken
	s.mu.Unlock()
	data["Waiting"] = len(policy.Open(v.recs))
	var b bytes.Buffer
	if err := s.pages.ExecuteTemplate(&b, page, data); err != nil {
		s.fail(v.w, err)
		return
	}
	v.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v.w.Write(b.Bytes())
}

// may asks without a record, to decide which buttons a page shows.
func (v *visit) may(q ports.AuthRequest) ports.Decision {
	q.Actor, q.Role = v.who.ID, v.who.Role
	return v.policy.Authorize(q)
}

// perPage keeps a page small when the log is long.
const perPage = 100

// page cuts list to the part that the query asks for. more is the number of the next part, or 0.
func page[T any](v *visit, list []T) (part []T, more int) {
	n, _ := strconv.Atoi(v.r.FormValue("page"))
	n = min(max(n, 1), len(list)/perPage+1)
	from := (n - 1) * perPage
	to := min(from+perPage, len(list))
	if to < len(list) {
		more = n + 1
	}
	return list[from:to], more
}

// short is the address of a request without the host, which is the same for nearly all of them.
func short(address string) string {
	if u, err := url.Parse(address); err == nil && len(u.Path) > 1 {
		return strings.TrimPrefix(u.Path, "/")
	}
	return address
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func (s *server) queue(v *visit) {
	all := rows(v.recs)
	type tab struct {
		Name, Group string
		N           int
	}
	tabs := []tab{{"All", "", len(all)}, {"Waiting", "waiting", 0}, {"Moving", "running", 0}, {"Handed over", "done", 0}, {"Stopped", "stopped", 0}}
	for _, j := range all {
		tabs[slices.IndexFunc(tabs, func(t tab) bool { return t.Group == j.Group() })].N++
	}
	group, q := v.r.FormValue("show"), strings.ToLower(strings.TrimSpace(v.r.FormValue("q")))
	list := slices.DeleteFunc(slices.Clone(all), func(j *row) bool {
		return group != "" && j.Group() != group || !strings.Contains(strings.ToLower(j.Job+"\n"+j.Title()+"\n"+j.scope()), q)
	})
	first := func(j *row) int { return slices.Index([]string{"waiting", "running"}, j.Group()) }
	slices.SortStableFunc(list, func(a, b *row) int { // what waits for a person, then what moves, then the rest
		return cmp.Compare(uint(first(a)), uint(first(b)))
	})
	part, more := page(v, list)
	title := "No job is moving"
	if tabs[2].N > 0 {
		title = count(tabs[2].N, "job is moving", "jobs are moving")
	}
	if tabs[1].N > 0 {
		title += ", " + count(tabs[1].N, "waits", "wait")
	}
	data := map[string]any{"Jobs": part, "More": more, "Heads": heads(all), "Tabs": tabs, "Group": group, "Query": v.r.FormValue("q"),
		"Any": len(all) > 0, "State": s.state(v), "Sum": summed(v.recs, all), "Front": group == "" && q == "" && v.r.FormValue("page") == ""}
	data["Near"] = s.nearLimits(time.Now())
	data["BrokenBefore"] = results.BrokenBefore(v.recs, s.config())
	s.need(v, data)
	if group != "" || q != "" {
		delete(data, "Need") // the list is for the whole factory, and a search asks for something else
	}
	s.show(v, "queue", title, data)
}

// reviewed is what a second review said about one request.
type reviewed struct {
	Classes, Model, Why string
	State               string // passed, failed, or empty while nobody asked
	Places              []answered
	Findings            []autonomy.Finding
}

// answered is one place of a change with the answer about it.
type answered struct {
	At, Class, Text, State, Happens, Harm, Undo string
}

// secondOf returns a second review for each request of a job that needs one.
func secondOf(units []*autonomy.Unit, job string) (out []reviewed) {
	yes := func(b *bool) string {
		switch {
		case b == nil:
			return "it did not say"
		case *b:
			return "yes"
		}
		return "no"
	}
	for _, u := range units {
		if u.Job != job || u.Second == nil {
			continue
		}
		var names []string
		for _, class := range u.Second.Classes {
			names = append(names, className(class))
		}
		x := reviewed{Classes: strings.Join(names, ", ")}
		var r autonomy.Review
		switch {
		case u.Reviewed != nil:
			r = *u.Reviewed
			x.Model, x.Why, x.Findings, x.State = r.Model, r.Why, r.Findings, verdict(r.Yes)
		case u.Asked:
			x.State, x.Why = "failed", "it began and gave no answer yet"
		}
		for i, p := range u.Second.Places {
			a := answered{At: fmt.Sprintf("%s:%d", p.File, p.Line), Class: p.Class, Text: p.Text}
			if p.Line == 0 {
				a.At = p.File
			} else if p.Old {
				a.At += " before the change"
			}
			for _, said := range r.Answers {
				if said.Place != i+1 {
					continue
				}
				a.Happens, a.Harm, a.Undo = said.Happens, yes(said.Harm), yes(said.Undo)
				a.State = verdict(a.Harm == "no" && a.Undo == "yes")
			}
			if a.State == "" && u.Reviewed != nil {
				a.State = "failed"
			}
			x.Places = append(x.Places, a)
		}
		out = append(out, x)
	}
	return out
}

type line struct {
	Seq                       int
	At, Actor, Action, Detail string
	Job                       string
}

func lineOf(r audit.Record) line {
	var b bytes.Buffer
	json.Indent(&b, r.Detail, "", "  ")
	return line{r.Seq, r.At, r.Actor, r.Action, b.String(), r.Job}
}

func (s *server) job(v *visit) {
	key := v.r.FormValue("key")
	list := rows(v.recs)
	i := slices.IndexFunc(list, func(j *row) bool { return j.Job == key })
	if i < 0 {
		s.say(v.w, http.StatusNotFound, "No such job.")
		return
	}
	var lines []line
	for _, r := range v.recs {
		if r.Job == key {
			lines = append(lines, lineOf(r))
		}
	}
	asked := afterwards.AskedOf(s.env.Data)
	merges := list[i].merges(asked, time.Now())
	unsettled := asked[key].Problem != "" || slices.ContainsFunc(merges, func(m merge) bool { return m.State != "merged" })
	waits := len(merges) > 0 && !slices.ContainsFunc(merges, func(m merge) bool { return m.State != "open" && m.State != "closed" }) // nothing of it is merged
	units := autonomy.Replay(v.recs, false).Units
	known := slices.ContainsFunc(units, func(u *autonomy.Unit) bool { return u.Job == key && (u.Merged || !u.Done && !waits) })
	var live *trace.Live
	if l, ok := trace.Now(s.env.Data, key); ok && list[i].Group() == "running" {
		live = &l
	}
	data := map[string]any{"Live": live, "Open": s.openings(key), "Local": s.local, "Job": list[i], "Lines": lines, "Stations": stations, "Merges": merges, "Second": secondOf(units, key), "TicketProblem": asked[key].Problem,
		"MayCheck":  unsettled && len(merges) > 0 && v.may(ports.AuthRequest{Action: "start"}).Allow,
		"MayAgain":  v.may(ports.AuthRequest{Action: "start"}).Allow,
		"MayRevert": known && list[i].State != "reverted" && v.may(ports.AuthRequest{Action: "cancel"}).Allow}
	s.fate(v, key, data)
	s.show(v, "job", "Job "+key, data)
}

func (s *server) approvals(v *visit) {
	type item struct {
		policy.Wanted
		Hash string
		Can  ports.Decision
	}
	var items []item
	for _, w := range policy.Open(v.recs) {
		items = append(items, item{w, w.Hash(), v.policy.MayApprove(w, v.who.ID, v.who.Role)})
	}
	title := "No plan waits for approval"
	if len(items) > 0 {
		title = count(len(items), "plan waits for approval", "plans wait for approval")
	}
	s.show(v, "approvals", title, map[string]any{"Items": items, "Ask": true, "Every": v.policy.NeedsPerson("all"), "Classes": strings.Join(v.policy.PlanApproval, ", ")})
}

// chart is a bar for each day, with the geometry worked out here because the pages allow no style
// inside the HTML.
type chart struct {
	W, H, Base  int
	Left, Right int // where the lines start and end
	TickX       int // where the numbers beside the lines end
	Bars        []bar
	Ticks       []tick
	LimitY      int // 0: far above the bars, so only the text names it
}

type bar struct {
	Day        string
	USD        float64
	X, Y, W, H int
	NoPrice    bool
	Guess      string
	Label      bool // the highest one carries its number
	Name       bool // the day is written below it
}

type tick struct {
	Y    int
	Text string
}

const days = 30

func money(v float64) string {
	if math.IsInf(v, 1) {
		return "no limit"
	}
	return fmt.Sprintf("%.2f", v)
}

func costChart(byDay map[string]*spend, today time.Time, limit float64) chart {
	c := chart{W: 790, H: 220, Base: 190, Left: 48, Right: 750, TickX: 42}
	top, highest := 0.0, -1
	for i := range days {
		b := bar{Day: today.AddDate(0, 0, i-days+1).Format(time.DateOnly), W: 16, X: 56 + i*23, Name: (days-1-i)%7 == 0}
		if d := byDay[b.Day]; d != nil {
			b.USD, b.NoPrice, b.Guess = d.USD, d.NoPrice, d.Guess()
		}
		if b.USD > top {
			top, highest = b.USD, i
		}
		c.Bars = append(c.Bars, b)
	}
	if highest < 0 {
		return c
	}
	c.Bars[highest].Label = true
	near := limit > 0 && limit <= 2*top
	if near {
		top = max(top, limit)
	}
	step := math.Pow(10, math.Floor(math.Log10(top))) // 1, 2 or 5 of it, for two to five lines
	for _, f := range []float64{.2, .5, 1, 2} {
		if top/(step*f) <= 5 {
			step *= f
			break
		}
	}
	top = math.Ceil(top/step-1e-9) * step
	y := func(usd float64) int { return c.Base - int(math.Round(usd/top*float64(c.Base-24))) }
	format, longest := "%.0f", 0
	if step < 1 {
		format = "%.2f"
	}
	for v := 0.0; v <= top+step/2; v += step {
		text := fmt.Sprintf(format, v)
		longest = max(longest, len(text))
		c.Ticks = append(c.Ticks, tick{y(v), text})
	}
	more := max(0, 8*longest-c.TickX) // 8 units hold one character of the font of the chart
	c.W, c.Left, c.Right, c.TickX = c.W+more, c.Left+more, c.Right+more, c.TickX+more
	if near {
		c.LimitY = y(limit)
	}
	for i := range c.Bars {
		b := &c.Bars[i]
		b.X += more
		if b.Y = y(b.USD); b.USD > 0 {
			b.Y = min(b.Y, c.Base-2) // a little is not nothing
		}
		b.H = c.Base - b.Y
	}
	return c
}

func (s *server) cost(v *visit) {
	byDay := map[string]*spend{}
	var list, models []*spend
	for _, r := range v.recs {
		var d audit.Spend
		if r.Action != "usage" || json.Unmarshal(r.Detail, &d) != nil || len(r.At) < 10 {
			continue
		}
		day := r.At[:10]
		if byDay[day] == nil {
			byDay[day] = &spend{Name: day}
			list = append(list, byDay[day])
		}
		byDay[day].add(d.Usage)
		named(&models, who(d)).add(d.Usage)
	}
	slices.Reverse(list)
	var jobs []*spend
	for _, j := range rows(v.recs) {
		if j.Spend.Calls > 0 {
			jobs = append(jobs, &j.Spend)
		}
	}
	now, c := time.Now().UTC(), s.config()
	today := byDay[now.Format(time.DateOnly)]
	if today == nil {
		today = &spend{}
	}
	jobs, more := page(v, jobs)
	since := ""
	if len(list) > 0 {
		since = list[len(list)-1].Name
	}
	title := fmt.Sprintf("%.2f of %.2f US dollars used today", today.USD, c.Limit("usd_per_day"))
	if math.IsInf(c.Limit("usd_per_day"), 1) {
		title = fmt.Sprintf("%.2f US dollars used today, no limit", today.USD)
	}
	if g := today.Guess(); g != "" {
		title += " (" + g + ")"
	}
	limits, err := quota.All(s.env.Data, c, now)
	if err != nil { // the money is still worth a page
		fmt.Fprintln(os.Stderr, "panel: the limits of the providers:", err)
	}
	s.show(v, "cost", title, map[string]any{"Unread": err != nil, "Plans": limitRows(limits, false, now), "Keys": limitRows(limits, true, now), "Guess": estimates(c) || slices.ContainsFunc(models, func(m *spend) bool { return m.Guesses > 0 }),
		"Chart": costChart(byDay, now, c.Limit("usd_per_day")), "Days": list, "Models": models, "Jobs": jobs, "More": more,
		"Since": since, "PerRun": c.Limit("usd_per_run"), "PerDay": c.Limit("usd_per_day")})
}

// routeName says in words what a route connects.
func routeName(r config.Route) string {
	if r.Name != "" {
		return r.Name
	}
	return fmt.Sprintf("%s to %s", r.From.Connection, strings.Join(r.To.Repos, ", "))
}

func (s *server) autonomy(v *visit) {
	c, state := s.config(), autonomy.Replay(v.recs, false)
	type class struct {
		Name, Level string
		Protected   bool
		Trust       autonomy.Trust
		Off         *autonomy.Off // why the project does not merge at once now
		Second      bool          // a second review decides
		Back        *autonomy.Back
	}
	type route struct {
		Name, id string
		Classes  []class
	}
	var routes []*route
	for _, r := range c.Routes {
		names := append([]string{"code"}, r.SecondClasses()...)
		if m, ok := r.Autonomy.(map[string]any); ok {
			for k := range m {
				if k != "default" {
					names = append(names, k)
				}
			}
		}
		x := &route{Name: routeName(r), id: autonomy.RouteID(c, r)}
		for k := range state.Trust {
			if k.Route == x.id {
				names = append(names, k.Class)
			}
		}
		for _, u := range state.Units {
			if u.Route == x.id {
				names = append(names, u.Class)
			}
		}
		slices.Sort(names)
		for _, n := range slices.Compact(names) {
			x.Classes = append(x.Classes, class{n, r.Level(n, c.Protected()), n == "" || n == "unclassified" || slices.Contains(c.Protected(), n), state.Trust[autonomy.Key{Route: x.id, Class: n}], state.Locked(c, r), r.Asks(n), state.WentBack(c, r, n)})
		}
		routes = append(routes, x)
	}
	second := slices.ContainsFunc(c.Routes, func(r config.Route) bool { return slices.ContainsFunc(r.SecondClasses(), r.Asks) })
	units := slices.Clone(state.Units)
	slices.Reverse(units)
	units, more := page(v, units)
	s.show(v, "autonomy", "What the factory may merge", map[string]any{"Routes": routes, "Units": units, "More": more, "Needed": autonomy.Needed,
		"Protected": c.Protected(), "Second": second, "Ticks": make([]struct{}, autonomy.Needed)})
}

func (s *server) records(v *visit) {
	job, action := strings.TrimSpace(v.r.FormValue("job")), strings.TrimSpace(v.r.FormValue("action"))
	var names []string
	var list []line
	for _, r := range slices.Backward(v.recs) {
		if !slices.Contains(names, r.Action) {
			names = append(names, r.Action)
		}
		if (job == "" || r.Job == job) && (action == "" || r.Action == action) {
			list = append(list, lineOf(r))
		}
	}
	slices.Sort(names)
	last := ""
	if len(v.recs) > 0 {
		last = v.recs[len(v.recs)-1].Hash
	}
	part, more := page(v, list)
	s.show(v, "log", count(len(v.recs), "record, none changed", "records, none changed"), map[string]any{"Lines": part, "More": more, "Actions": names, "Job": job, "Action": action, "Hash": last})
}

// setup shows how the factory is built. Only named fields leave the config, never a whole block:
// a block may hold a secret.
func (s *server) setup(v *visit) {
	c := s.config()
	type end struct{ Name, Type, Host, Place string }
	at := func(name string, conn config.Connection) end {
		return end{name, conn.Type, conn.Home(), conn.Path}
	}
	type route struct {
		N                    int
		Name                 string
		From, To             end
		Labels, Repos, Packs []string
		Engine, Level        string
		Auto                 bool
		Base                 bool // it stands in the file that ours extends
		Dark                 bool // the settings ask for it
	}
	var routes []route
	for i, r := range c.Routes {
		to := at(r.To.Connection, c.Connections[r.To.Connection])
		routes = append(routes, route{i, routeName(r), at(r.From.Connection, c.Tracker(r)), to, r.From.Labels, r.Project().Repos, r.Pack, cmp.Or(r.Engine, "builtin"), r.Level("code", c.Protected()), r.Alone(), c.FromBase(i), r.WantsDark()})
	}
	type connection struct {
		end
		Token   string
		Missing bool
		File    bool
	}
	var connections []connection
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		conn := c.Connections[name]
		connections = append(connections, connection{at(name, conn), variable(conn.Token), unset(conn.Token), conn.Type == "file"})
	}
	features, total := featureList(c)
	type model struct{ Role, Harness, Provider, Model, Effort string }
	var models []model
	for role, m := range c.Models {
		models = append(models, model{role, m.Harness, m.Provider, m.Model, c.Efforts[role]})
	}
	slices.SortFunc(models, func(a, b model) int { return strings.Compare(a.Role, b.Role) })
	type limit struct {
		Name, Value string
		Default     bool
	}
	var limits []limit
	for _, r := range config.Ranges {
		_, set := c.Limits[r.Name]
		value := number(c.Limit(r.Name))
		if strings.HasPrefix(r.Name, "usd_") {
			value = money(c.Limit(r.Name))
		}
		limits = append(limits, limit{r.Text, value, !set})
	}
	s.mu.Lock()
	rev, broken := s.revision, s.broken
	s.mu.Unlock()
	names, laid := s.laid(c)
	s.show(v, "setup", "How this factory is set up", map[string]any{"Histories": results.Histories(v.recs, c), "Routes": routes, "Connections": connections, "MayChange": s.mayChange(v), "Extends": c.Extends(), "MayAsk": s.mayAsk(v), "Features": features, "FeatureCount": total, "Models": models, "Ways": ways(c),
		"Limits": limits, "Laid": laid, "LaidNames": strings.Join(names, ", "), "Misfit": laid && broken, "Revision": rev})
}
