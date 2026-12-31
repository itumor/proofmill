package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

const (
	hardTries  = 3                   // a merged job with so many tries was hard
	learnedFor = 30 * 24 * time.Hour // an older job is left alone
	learnUSD   = 2.0                 // for each day (UTC), when learn_usd_per_day does not say it
	learnFails = 3                   // so often a job may break off before it is left alone
	mostNamed  = 10                  // checks, and files, that a draft names
	// learnJob stands before the name of the job in the log. The colon keeps it out of the results, and the
	// money of the day is the sum of what is booked under such names.
	learnJob = "learn:"
)

// Place waits for a free place to work in. held ends as soon as a ticket wants the place, and free gives it
// back. ok is false when no work may start any more.
type Place func(ctx context.Context) (held context.Context, free func(), ok bool)

// Learns reports whether the factory drafts and tests lessons by itself.
func Learns(c *config.Config) bool {
	f := c.Feature("memory")
	return f.On && f.Settings["learn"] == true
}

// Learn drafts a lesson for one job that was hard or stopped, does the job again three times with it and three
// times without it, and opens a draft request when it helped. It returns when that job is done, when there is
// none, or when the money for today is used up. Each finished replay is in the log, so a later call goes on
// where this one ended.
func Learn(ctx context.Context, e command.Env, place Place) error {
	if !Learns(e.Config) {
		return nil
	}
	perDay, err := learnMoney(e.Config)
	if err != nil {
		return err
	}
	l := &learner{e: e, perDay: perDay}
	for ctx.Err() == nil {
		// Without work, no place is taken.
		if p, _, err := l.next(); err != nil || p == nil {
			return err
		}
		held, free, ok := place(ctx)
		if !ok {
			return nil
		}
		lost := false
		more, err := func() (bool, error) {
			defer free()                                // ends held too
			defer func() { lost = held.Err() != nil }() // so this comes first
			return l.step(held)
		}()
		if lost && ctx.Err() == nil {
			continue // a ticket has the place now. What was not finished counts for nothing.
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return nil
}

func learnMoney(c *config.Config) (float64, error) {
	usd := learnUSD
	switch v := c.Feature("memory").Settings["learn_usd_per_day"].(type) {
	case nil:
	case float64:
		usd = v
	case int:
		usd = float64(v)
	default:
		usd = math.NaN()
	}
	if !(usd >= 0) || math.IsInf(usd, 1) {
		return 0, errors.New("memory.learn_usd_per_day must be a number of US dollars, 0 or more")
	}
	return usd, nil
}

// learner works on one job.
type learner struct {
	e      command.Env
	perDay float64
	log    *audit.Log // nil until the first step
	desk   desk
	repo   string // that desk is for
}

// pupil is a job with what the log knows about its lesson.
type pupil struct {
	job           string
	repo          string
	lesson        *drafted // nil: nothing is drafted yet
	with, without []bool
	fails         int
	ended         bool
}

func (p *pupil) replayed() bool { return len(p.with) >= replays && len(p.without) >= replays }

// drafted is the detail of "lesson.drafted".
type drafted struct {
	Lesson string `json:"lesson"`
	Text   string `json:"text"`
	Replay replay `json:"replay"`
}

// replayed is the detail of "lesson.replayed".
type replayed struct {
	Lesson string `json:"lesson"`
	With   bool   `json:"with"`
	Passed bool   `json:"passed"`
}

// errNever marks an error that another try does not change.
var errNever = errors.New("this job teaches nothing")

// next finds the job to work on: one that has begun already, or else the newest. It is nil when there is none,
// and when its next step costs money and that of today is used up.
func (l *learner) next() (*pupil, []audit.Record, error) {
	recs, err := audit.Read(audit.File(l.e.Data))
	if err != nil {
		return nil, nil, err
	}
	p := hardest(recs, l.e.Config, time.Now())
	if p == nil || p.lesson != nil && p.replayed() {
		return p, recs, nil
	}
	if mine, all := usedToday(recs, time.Now()); mine >= l.perDay || all > 0 && all >= l.e.Config.Limit("usd_per_day") {
		return nil, recs, nil
	}
	return p, recs, nil
}

// usedToday returns what the lessons and what all jobs used today (UTC).
func usedToday(recs []audit.Record, now time.Time) (mine, all float64) {
	day := now.UTC().Format(time.DateOnly)
	for _, r := range recs {
		var s audit.Spend
		if r.Action != "usage" || !strings.HasPrefix(r.At, day) || json.Unmarshal(r.Detail, &s) != nil {
			continue
		}
		if all += s.Usage.USD; strings.HasPrefix(r.Job, learnJob) {
			mine += s.Usage.USD
		}
	}
	return mine, all
}

// tried counts the new tries of a job, of the writer or of another step, in all its runs.
type tried struct{ n, last, back int }

func (t *tried) take(r audit.Record) {
	switch {
	case r.Action == "recover":
		var d struct{ Try int }
		json.Unmarshal(r.Detail, &d)       // what does not fit stays empty
		if d.Try == 0 || d.Try != t.back { // else a drain gave this try back, and it is told a second time
			t.n++
		}
		t.last, t.back = d.Try, 0
	case r.Action == "job.waiting" && t.last > 0:
		var d struct{ Result struct{ Reason string } }
		json.Unmarshal(r.Detail, &d) // what does not fit stays empty
		if t.back = 0; results.Drained(d.Result.Reason) {
			t.back = t.last
		}
		t.last = 0
	case r.Action == "job.waiting": // it did not begin, so the try is still to come
	case strings.HasPrefix(r.Action, "job."):
		t.last, t.back = 0, 0
	}
}

func hardest(recs []audit.Record, c *config.Config, now time.Time) *pupil {
	known := map[string]*pupil{}
	var begun []*pupil
	tries, repos := map[string]*tried{}, map[string][]string{}
	for _, r := range recs {
		job, mine := strings.CutPrefix(r.Job, learnJob)
		if !mine {
			if tries[job] == nil {
				tries[job] = &tried{}
			}
			tries[job].take(r)
			switch r.Action {
			case "plan":
				var d struct{ Plan contract.Plan }
				json.Unmarshal(r.Detail, &d) // what does not fit stays empty
				repos[job] = nil
				for _, x := range d.Plan.Changes {
					if !slices.Contains(repos[job], x.Repo) {
						repos[job] = append(repos[job], x.Repo)
					}
				}
			case "lesson.proposed": // a person was faster
				if known[job] == nil {
					known[job] = &pupil{job: job, ended: true}
				}
			}
			continue
		}
		p := known[job]
		if p == nil {
			p = &pupil{job: job}
			known[job] = p
			begun = append(begun, p)
		}
		p.take(r)
	}
	for _, p := range begun {
		if !p.ended && p.lesson != nil {
			p.repo = p.lesson.Replay.Repo
			return p
		}
	}
	for _, j := range results.Of(recs, c, now) {
		hard := j.Outcome.Merged() && 1+tries[j.Key].n >= hardTries
		stopped := j.Outcome == results.Stopped && j.Needs() // else the next run goes on with it
		p := known[j.Key]
		if !hard && !stopped || p != nil && p.ended || now.Sub(j.Last) > learnedFor || len(repos[j.Key]) != 1 {
			continue
		}
		repo := repos[j.Key][0]
		if !slices.ContainsFunc(c.Routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, repo) }) {
			continue
		}
		if p == nil {
			p = &pupil{job: j.Key}
		}
		p.repo = repo
		return p
	}
	return nil
}

func (p *pupil) take(r audit.Record) {
	switch r.Action {
	case "lesson.drafted":
		var d drafted
		if json.Unmarshal(r.Detail, &d) == nil {
			p.lesson, p.with, p.without = &d, nil, nil
		}
	case "lesson.replayed":
		var d replayed
		if json.Unmarshal(r.Detail, &d) != nil {
			return
		}
		if d.With {
			p.with = append(p.with, d.Passed)
		} else {
			p.without = append(p.without, d.Passed)
		}
	case "lesson.delayed":
		p.fails++
	case "lesson.learned", "lesson.unjudged":
		p.ended = true
	}
}

// step does the next piece of work: the draft, one replay, or the verdict. more is false when nothing is left
// to do now.
func (l *learner) step(ctx context.Context) (more bool, err error) {
	p, recs, err := l.next() // while it waited for a place, a ticket may have used the money
	if err != nil || p == nil {
		return false, err
	}
	name := learnJob + p.job
	if l.log == nil || l.repo != p.repo { // a newer job can come first until a draft is there
		if !slices.ContainsFunc(l.e.Config.Routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, p.repo) }) {
			s, err := afterwards.Open(l.e)
			if err == nil {
				err = s.Record("lesson.unjudged", name, map[string]string{"reason": "no route leads to " + p.repo})
			}
			return false, err
		}
		if l.desk, err = open(l.e, p.repo, p.job); err != nil {
			return false, err
		}
		l.repo = p.repo
		if l.log, err = audit.Open(audit.File(l.e.Data)); err != nil {
			return false, err
		}
	}
	switch {
	case p.lesson == nil:
		more, err = true, l.draft(ctx, p, recs)
	case !p.replayed():
		more, err = l.replay(ctx, p, recs)
	default:
		err = l.judge(ctx, p)
	}
	if err == nil || ctx.Err() != nil {
		return more, err
	}
	_, _, secrets := l.desk.forge.Remote(p.repo)
	_, _, own := l.desk.forge.Remote(l.desk.store)
	why := map[string]string{"reason": patch.Hide(err.Error(), append(slices.Clone(secrets), own...))}
	if p.lesson != nil {
		why["lesson"] = p.lesson.Lesson
	}
	if errors.Is(err, errNever) || p.fails+1 >= learnFails {
		return false, l.desk.Record("lesson.unjudged", name, why)
	}
	return false, errors.Join(fmt.Errorf("the lesson of job %s: %s", p.job, why["reason"]), l.desk.Record("lesson.delayed", name, why))
}

func (l *learner) draft(ctx context.Context, p *pupil, recs []audit.Record) error {
	d := l.desk
	if !slices.ContainsFunc(recs, func(r audit.Record) bool { // without it the job cannot be done again
		var x struct{ Ticket contract.Ticket }
		return r.Job == p.job && r.Action == "plan" && json.Unmarshal(r.Detail, &x) == nil && x.Ticket.Key == p.job
	}) {
		return fmt.Errorf("%w: the log has no ticket of it", errNever)
	}
	r, err := d.again(ctx, p.repo, p.job)
	if err != nil {
		return err
	}
	if len(r.Checks) == 0 {
		return fmt.Errorf("%w: its plan has no check for %s", errNever, p.repo)
	}
	files, err := d.filesAt(ctx, r)
	if err != nil {
		return err
	}
	text := lessonFrom(recs, l.e.Config, p.job, r.Ticket, files)
	if text == "" {
		return fmt.Errorf("%w: the log names no cause and no check", errNever)
	}
	_, _, secrets := d.forge.Remote(p.repo)
	if why := problem(text, secrets); why != "" {
		return fmt.Errorf("%w: refused: %s", errNever, why)
	}
	name, content, err := d.named(ctx, p.repo, p.job, text)
	if err != nil {
		return err
	}
	return d.Record("lesson.drafted", learnJob+p.job, drafted{name, content, r})
}

// filesAt returns the names of all files of the repo at the commit where the job began.
func (d desk) filesAt(ctx context.Context, r replay) (map[string]bool, error) {
	tmp, remove, err := scratch.Dir("proofmill-learn-")
	if err != nil {
		return nil, err
	}
	defer remove()
	url, env, _ := d.forge.Remote(r.Repo)
	dir := filepath.Join(tmp, "code.git")
	if _, err := patch.Git(ctx, tmp, env, nil, "clone", "--quiet", "--bare", "--no-tags", "--", url, dir); err != nil {
		return nil, err
	}
	list, err := patch.Git(ctx, dir, nil, nil, "ls-tree", "-r", "-z", "--name-only", r.Base)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range strings.Split(string(list), "\x00") {
		out[f] = f != ""
	}
	return out, nil
}

// lessonFrom writes the draft: fixed words about each cause, the checks that failed, and the planned files that
// the repo had already. Everything else, and every name that has words of the ticket, is left out. It is ""
// when the log names neither a cause nor a check.
func lessonFrom(recs []audit.Record, c *config.Config, job string, t contract.Ticket, files map[string]bool) string {
	var reasons, checks, paths []string
	once := func(to *[]string, s string) {
		if !slices.Contains(*to, s) && len(*to) < mostNamed {
			*to = append(*to, s)
		}
	}
	cause := func(x *results.Cause) {
		if x != nil && x.Group != results.NoCause {
			once(&reasons, fixed(x.Text))
		}
	}
	tries := tried{n: 1}
	for _, r := range recs {
		if r.Job != job {
			continue
		}
		var d struct {
			Repo, CI, Cause string
			Evidence        []contract.Evidence
			Plan            contract.Plan
		}
		json.Unmarshal(r.Detail, &d) // what does not fit stays empty
		tries.take(r)
		switch r.Action {
		case "recover":
			cause(causeOf(r, d.Repo, d.Cause, c))
		case "ci":
			if d.CI == "failed" {
				once(&reasons, "the checks of the request failed")
			}
		case "round":
			for _, x := range d.Evidence {
				name := bare(x.Name)
				if x.Result != "passed" && x.Result != "skipped" && !fromTicket(name, t) && plain(name) {
					once(&checks, name)
				}
			}
		case "plan":
			paths = nil
			for _, x := range d.Plan.Changes {
				for _, f := range x.Files {
					if files[f] && plain(f) {
						once(&paths, f)
					}
				}
			}
		}
	}
	head := fmt.Sprintf("# Job %s needed %d tries\n\n", job, tries.n)
	for _, j := range results.Of(recs, c, time.Now()) {
		if j.Key == job && j.Outcome == results.Stopped {
			head = fmt.Sprintf("# Job %s stopped\n\n", job)
			cause(j.Cause)
		}
	}
	if len(reasons)+len(checks) == 0 {
		return ""
	}
	for _, x := range reasons {
		head += "- Cause: " + x + "\n"
	}
	for _, x := range checks {
		head += "- Check that failed: `" + x + "`\n"
	}
	for _, x := range paths {
		head += "- File of the plan: `" + x + "`\n"
	}
	return head + "\nBefore you plan a similar change, say in the plan how it avoids this.\n"
}

// causeOf finds the cause of one failed try in the way in which results finds that of a stopped job.
func causeOf(r audit.Record, repo, reason string, c *config.Config) *results.Cause {
	state := "failed"
	if repo != "" { // the writer goes on with what refused its change
		if state = "refused"; !strings.HasPrefix(reason, "refused: ") {
			reason = "refused: " + reason
		}
	}
	end, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
	yes := json.RawMessage(`{"allow":true}`)
	jobs := results.Of([]audit.Record{{At: r.At, Job: r.Job, Action: "gate.start", Detail: yes}, {At: r.At, Job: r.Job, Action: "gate.plan", Detail: yes},
		r, {At: r.At, Job: r.Job, Action: "job." + state, Detail: end}}, c, time.Now())
	if len(jobs) != 1 {
		return nil
	}
	return jobs[0].Cause
}

var (
	repoInCause = regexp.MustCompile(`^a check of \S+ did not pass$`)
	repoBehind  = regexp.MustCompile(` \(a check of \S+\)$`)
	planCheck   = regexp.MustCompile(`^plan(: | of [^\s:]+: )`)
)

// fixed takes the name of a repo out of a cause, because it was cut from the name of a check.
func fixed(cause string) string {
	return repoBehind.ReplaceAllString(repoInCause.ReplaceAllString(cause, "a check did not pass"), "")
}

// bare is the name of a check without what the factory puts before it, on one line.
func bare(name string) string {
	return strings.Join(strings.Fields(planCheck.ReplaceAllString(name, "")), " ")
}

// plain reports whether a name can stand between backticks as it is.
func plain(s string) bool {
	return s != "" && len(s) <= 200 && router.Visible(s) == s && !strings.ContainsAny(s, "`\r\n")
}

// fromTicket reports whether the ticket contains a name, or three words of it in a row. Case and signs do not
// count: the model that names a check often takes the words of the ticket.
func fromTicket(name string, t contract.Ticket) bool {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	told, in := strings.Join(words(t.Title+"\n"+t.Body), " "), words(name)
	for i := 0; i == 0 || i+3 <= len(in); i++ {
		if strings.Contains(told, strings.Join(in[i:min(i+3, len(in))], " ")) { // also a name without a word
			return true
		}
	}
	return false
}

// replay does the job once more, in turns with the lesson and without it.
func (l *learner) replay(held context.Context, p *pupil, recs []audit.Record) (more bool, err error) {
	d, name, day, run := l.desk, learnJob+p.job, l.e.Config.Limit("usd_per_day"), l.e.Config.Limit("usd_per_run")
	before, _ := usedToday(recs, time.Now())
	ctx, done := audit.Watch(held, l.log, l.e.Actor, name, min(l.perDay-before, run), day)
	defer done()
	tmp, remove, err := scratch.Dir("proofmill-learn-")
	if err != nil {
		return false, err
	}
	defer remove()
	files, _, err := read(ctx, d.forge, d.store, p.repo, tmp)
	if err != nil {
		return false, err
	}
	var lessons []ports.Lesson // that a job gets now
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".md") && f.Path != p.lesson.Lesson && problem(f.Text, nil) == "" {
			lessons = append(lessons, f)
		}
	}
	if len(lessons) >= maxLessons {
		return false, fmt.Errorf("%w: %s has %d lessons already, and a job gets no more", errNever, p.repo, maxLessons)
	}
	with := len(p.with) <= len(p.without)
	if with {
		lessons = append(lessons, ports.Lesson{Path: p.lesson.Lesson, Text: p.lesson.Text})
		slices.SortFunc(lessons, func(a, b ports.Lesson) int { return strings.Compare(a.Path, b.Path) })
	}
	why, used, err := d.once(ctx, p.lesson.Replay, lessons, filepath.Join(tmp, "job"), "tests")
	limit := audit.Settle(ctx, used)
	if held.Err() != nil {
		return false, held.Err() // also a failure may only come from that
	}
	if limit != nil {
		recs, err := audit.Read(audit.File(l.e.Data))
		if err != nil {
			return false, err
		}
		mine, all := usedToday(recs, time.Now())
		switch {
		case all >= day, mine >= l.perDay && before > 0:
			return false, nil // the next day does this replay again, with all its money
		case mine >= l.perDay, mine-before >= run:
			return false, fmt.Errorf("%w: one replay costs more than it may: %w", errNever, limit)
		}
		return false, limit
	}
	if err != nil {
		return false, err
	}
	return true, d.Record("lesson.replayed", name, replayed{p.lesson.Lesson, with, why == ""})
}

// judge asks the keeper, and opens the request when the lesson helped.
func (l *learner) judge(ctx context.Context, p *pupil) error {
	d := l.desk
	out := struct {
		Lesson   string `json:"lesson"`
		With     []bool `json:"with"`
		Without  []bool `json:"without"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
		URL      string `json:"url,omitempty"` // the request that adds it
	}{Lesson: p.lesson.Lesson, With: p.with, Without: p.without}
	var err error
	if out.Decision, out.Reason, err = d.keep.Judge(ctx, out.Lesson, p.with, p.without); err != nil {
		return err
	}
	if out.Decision == "keep" {
		note := "Nobody asked for it: the factory drafted it, because this job stopped or needed three tries or more, and tested it. " + numbers(p.with, p.without) +
			". So few runs show a clear effect only.\n\n"
		o, state, err := d.offer(ctx, p.job, out.Lesson, p.lesson.Text, note, p.lesson.Replay)
		if err != nil {
			return err
		}
		if out.URL = o.URL; state != "" {
			out.Reason += "; a person " + state + " the request for it before"
		} else if err := d.Record("lesson.proposed", p.job, o); err != nil {
			return err
		}
	}
	return d.Record("lesson.learned", learnJob+p.job, out)
}

// numbers says how the replays ended. It does not take the words of a keeper, which can be a program of others.
func numbers(with, without []bool) string {
	count := func(l []bool) (n int) {
		for _, ok := range l {
			if ok {
				n++
			}
		}
		return n
	}
	return fmt.Sprintf("%d of %d replays passed with the lesson, %d of %d without it", count(with), len(with), count(without), len(without))
}
