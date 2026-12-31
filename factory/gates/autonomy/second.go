package autonomy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// The change of a class that always waits for a person can merge at once when the settings let a second review
// decide about the class. This file says when that review may be asked, what counts as a yes, and which class goes
// back to a person. Asking a model is the work of the package gates.

// Second is what a second review has to answer for one request. Without it a person decides, as before.
type Second struct {
	Classes  []string `json:"classes"`  // those that would wait for a person
	Declared string   `json:"declared"` // by the plan
	Patch    string   `json:"patch"`    // SHA-256 of the judged patch
	Places   []Place  `json:"places"`   // number 1 is the first
}

// Answer is what a second review says about one place.
type Answer struct {
	Place   int    `json:"place"` // its number, from 1
	File    string `json:"file"`
	Line    *int   `json:"line"`
	Happens string `json:"happens"`       // what the change does there
	Harm    *bool  `json:"harm"`          // it can destroy data, open an access or stop a service
	Undo    *bool  `json:"can_be_undone"` // to take the change back brings back what was there before
}

// Finding is something that speaks against a change.
type Finding struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Problem string `json:"problem"`
}

// Review is the record "autonomy.second".
type Review struct {
	Yes      bool      `json:"yes"`
	Why      string    `json:"why,omitempty"` // it is no yes
	Patch    string    `json:"patch"`         // SHA-256 of what the model saw
	Model    string    `json:"model,omitempty"`
	Verdict  string    `json:"verdict,omitempty"`
	Classes  []string  `json:"classes,omitempty"`
	Places   []Place   `json:"places,omitempty"`
	Answers  []Answer  `json:"answers,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
}

// SecondIn is everything that a second review sees. What the writer or the first review said is not a part of it,
// because a model tends to agree with an answer that it has read.
type SecondIn struct {
	Ticket  contract.Ticket
	Plan    contract.Plan
	Patch   []byte
	Places  []Place
	Sandbox ports.Sandbox
	Worker  ports.Worker
	Role    string
	Limits  contract.Limits
}

// AskSecond asks a model for a second review. The package that has the question sets it. A version without one
// leaves every such merge to a person.
var AskSecond = func(context.Context, SecondIn) (Review, contract.Usage, error) {
	return Review{}, contract.Usage{}, errors.New("this version cannot ask for a second review")
}

const (
	maxPlaces = 100     // nobody reads more answers than that, and a model answers them badly
	maxPatch  = 1 << 18 // a model does not read a longer one with the same care
)

// submodule is a change that only names a commit of another repo.
var submodule = regexp.MustCompile(`(?m)^[+-]Subproject commit `)

// PatchSum names a patch.
func PatchSum(diff []byte) string { return fmt.Sprintf("%x", sha256.Sum256(diff)) }

// guarded reports whether a change of this class waits for a person when nobody chose anything else.
func guarded(c *config.Config, class string) bool {
	return class == "" || slices.Contains(c.Guarded(), class)
}

// SecondFor returns what a second review has to answer before route r merges this change at once, or why a person
// decides about it. Both are empty for a change that needs neither.
func SecondFor(c *config.Config, r config.Route, declared string, diff []byte) (*Second, string) {
	places := Places(diff)
	if len(diff) == 0 {
		return nil, "nobody knows what it changes"
	}
	s := &Second{Declared: declared, Patch: PatchSum(diff), Places: places}
	for _, p := range places {
		if p.Class != "" && !slices.Contains(s.Classes, p.Class) {
			s.Classes = append(s.Classes, p.Class)
		}
	}
	placed := slices.Contains(s.Classes, declared)
	if !guarded(c, declared) {
		if len(places) == 0 {
			return nil, ""
		}
		if r.Level(declared, c.Protected()) != "auto_now" {
			return nil, "a change of class " + declared + " does not merge at once in this project"
		}
	} else if !placed { // a plan can know about a danger that no rule finds, and then nobody can ask about it
		return nil, fmt.Sprintf("the plan says that the class is %q, and no place of the change shows it", declared)
	}
	slices.Sort(s.Classes)
	for _, class := range s.Classes {
		if !r.Asks(class) {
			return nil, "a person decides about class " + class
		}
	}
	switch {
	case slices.ContainsFunc(places, func(p Place) bool { return p.Text == opaque }) || submodule.Match(diff) || !utf8.Valid(diff) || bytes.ContainsRune(diff, 0):
		return nil, "a part of the change is no text, so no review can read it"
	case len(places) > maxPlaces:
		return nil, fmt.Sprintf("the change has %d places that need an answer, and more than %d are for a person", len(places), maxPlaces)
	case len(diff) > maxPatch:
		return nil, "the change is too long for a second review"
	}
	return s, ""
}

// OpenAt is Open for a route whose settings can let a second review decide.
func OpenAt(record Record, c *config.Config, r config.Route, o ports.Opened, diff []byte, origin *contract.Origin) (string, error) {
	route, server, protected := RouteID(c, r), Server(c, r), c.Protected()
	if r.MayMerge() != 2 || !slices.ContainsFunc(r.SecondClasses(), r.Asks) || o.Level == "observe" {
		return Open(record, route, server, o.Class, o.Level, protected, o, diff, origin)
	}
	second, why := SecondFor(c, r, o.Class, diff)
	level := o.Level
	if guarded(c, o.Class) {
		// The level of a protected class is propose. The request is recorded all the same, so that the other
		// requests of the job wait for a person too.
		level = "auto_now"
	}
	reason, err := open(record, route, server, o.Class, level, protected, o, diff, origin, second)
	switch {
	case second != nil:
		reason = "a second review decides about " + strings.Join(second.Classes, ", ") + " when the CI of the forge passed and nothing else speaks against the merge"
	case why != "":
		reason += ": " + why
	}
	return reason, err
}

// Judge returns why r is no yes to every place of s, or "". A model that forgets a place has not read it.
func (s *Second) Judge(r Review) string {
	switch {
	case r.Patch != s.Patch:
		return "it saw another change than the one that was judged"
	case len(s.Places) == 0:
		return "there is no place that it could answer"
	case len(r.Findings) > 0:
		f := r.Findings[0]
		return fmt.Sprintf("it found something in %s:%d: %s", f.File, f.Line, f.Problem)
	case r.Verdict != "yes":
		if why := s.places(r); why != "" {
			return why
		}
		return "its verdict is not yes"
	}
	return s.places(r)
}

func (s *Second) places(r Review) string {
	got := map[int]bool{}
	for _, a := range r.Answers {
		if a.Place < 1 || a.Place > len(s.Places) {
			return fmt.Sprintf("it answered for a place %d that does not exist", a.Place)
		}
		p := s.Places[a.Place-1]
		at := fmt.Sprintf("%s:%d (%s)", p.File, p.Line, p.Class)
		switch {
		case got[a.Place]:
			return "it answered twice for " + at
		case a.File != p.File || a.Line == nil || *a.Line != p.Line:
			return "its answer for " + at + " names another place"
		case strings.TrimSpace(a.Happens) == "":
			return "it does not say what happens in " + at
		case a.Harm == nil || *a.Harm:
			return "it does not rule out harm in " + at
		case a.Undo == nil || !*a.Undo:
			return "it does not say that the change can be taken back in " + at
		}
		got[a.Place] = true
	}
	for i, p := range s.Places {
		if !got[i+1] {
			return fmt.Sprintf("it gave no answer for %s:%d (%s)", p.File, p.Line, p.Class)
		}
	}
	return ""
}

// Back is a class that a person decides about again in the repos of a project, whatever the settings say, because
// a merge after a second review went wrong.
type Back struct {
	Off
	Class string `json:"class"`
}

// back sends the classes of a job to a person when the factory merged it after a second review. A lock of the
// whole project is not enough, because it ends with the next good main branch.
func (s *State) back(job, why string, project bool) {
	for _, u := range s.Units {
		if u.Job != job || u.Second == nil || !u.Ours {
			continue
		}
		o := func() Off { // each with its own list, because the end of one lock shortens it in place
			return Off{Connection: connection(u.Route), Server: u.Server, Repos: []string{u.Repo}, Job: job, Why: why}
		}
		for _, class := range u.Second.Classes {
			s.Back = append(s.Back, Back{o(), class})
		}
		if project { // the record of a revert names no repo, see distrust
			s.Off = append(s.Off, o())
		}
	}
}

// chosen ends what back began, because an admin chose the second review again.
func (s *State) chosen(b Back) {
	for i, x := range s.Back {
		if x.Class == b.Class && x.near(b.Off) {
			s.Back[i].Repos = slices.DeleteFunc(x.Repos, b.has)
		}
	}
	s.Back = slices.DeleteFunc(s.Back, func(x Back) bool { return len(x.Repos) == 0 })
}

// WentBack returns why a person decides about class in this route again although its settings can say something
// else, or nil. One repo is enough, and another model or name of the connection changes nothing, as for Locked.
func (s State) WentBack(c *config.Config, r config.Route, class string) *Back {
	want := off(c, r)
	for i, b := range s.Back {
		if b.Class == class && b.near(want) && slices.ContainsFunc(b.Repos, want.has) {
			return &s.Back[i]
		}
	}
	return nil
}

// ChooseAgain lets a second review decide about class in the repos of a route again. Only an admin may ask for it.
func ChooseAgain(record Record, c *config.Config, r config.Route, class string) error {
	o := off(c, r)
	o.Why = "an admin chose the second review again"
	return record("autonomy.second_on", "", Back{o, class})
}

// person returns why a person decides about u today although a second review could have when it was opened, or "".
func (s State) person(c *config.Config, r config.Route, u *Unit) string {
	if d := u.Second.Declared; !slices.Contains(u.Second.Classes, d) && r.Level(d, c.Protected()) != "auto_now" {
		return "a change of class " + d + " does not merge at once in this project"
	}
	for _, class := range u.Second.Classes {
		if !r.Asks(class) {
			return "a person decides about class " + class + " in this project"
		}
		if b := s.WentBack(c, r, class); b != nil {
			return "a person decides about class " + class + " until an admin chooses the second review again: " + b.Why
		}
	}
	return ""
}

// second asks for the second review of u, once for each judged commit. It returns the line of the sweep, or
// yes when there is a good answer already.
func (s Sweeper) second(ctx context.Context, u *Unit, hold func(string) (string, error)) (line string, yes bool, err error) {
	if r := u.Reviewed; r != nil && r.Yes && r.Patch == u.Second.Patch {
		return "", true, nil
	}
	switch {
	case u.Reviewed != nil:
		line, err = hold("the second review did not say yes: " + u.Reviewed.Why)
		return line, false, err
	case u.Asked:
		line, err = hold("the second review began and gave no answer, so a person decides")
		return line, false, err
	case s.Second == nil:
		line, err = hold("nobody can ask for a second review")
		return line, false, err
	}
	if s.Look != nil { // a review costs money, so whatever is known to stop the merge comes first
		why, err := s.Look(ctx, u)
		if err != nil {
			why = "a question before the second review has no answer: " + err.Error()
		}
		if why != "" {
			line, bad := hold(why)
			return line, false, errors.Join(err, bad)
		}
	}
	e := event{Route: u.Route, Repo: u.Repo, ID: u.ID, Head: u.Head}
	if err := s.Record("autonomy.second_asked", u.Job, e); err != nil {
		return "", false, err
	}
	r, failed := s.Second(ctx, u)
	r.Classes, r.Places = u.Second.Classes, u.Second.Places
	if failed != nil {
		r.Yes, r.Why = false, "it gave no usable answer: "+failed.Error()
	} else {
		r.Why = u.Second.Judge(r)
		r.Yes = r.Why == ""
	}
	e.Second = &r
	if err := s.Record("autonomy.second", u.Job, e); err != nil {
		return "", false, errors.Join(failed, err)
	}
	if !r.Yes {
		line, err = hold("the second review did not say yes: " + r.Why)
		return line, false, errors.Join(failed, err)
	}
	if ctx.Err() != nil { // the review took longer than this look had
		return "the second review said yes, and the next look merges", false, nil
	}
	line, err = s.one(ctx, u, false) // the forge and the log can say something else by now
	return line, false, err
}

// Wanted returns the sums of the patches that a second review can still ask for.
func Wanted(recs []audit.Record) (sums map[string]bool) {
	sums = map[string]bool{}
	for _, u := range Replay(recs, true).Units {
		if u.Second != nil && !u.Done {
			sums[u.Second.Patch] = true
		}
	}
	return sums
}

// again keeps what a second review said when the record of the same commit was written anew.
func (u *Unit) again(o *Unit) {
	if u.Second != nil && o.Second != nil && u.Head == o.Head && u.Second.Patch == o.Second.Patch {
		u.Asked, u.Reviewed = o.Asked, o.Reviewed
	}
}

// LastPlan returns the plan that a job worked by, and its ticket. They belong together.
func LastPlan(recs []audit.Record, job string) (t contract.Ticket, p contract.Plan, err error) {
	for _, r := range recs {
		if r.Job != job || r.Action != "plan" {
			continue
		}
		var d struct {
			Plan   contract.Plan
			Ticket contract.Ticket
		}
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			return t, p, err
		}
		t, p = d.Ticket, d.Plan
	}
	if t.Key != job || len(p.Changes) == 0 {
		return t, p, errors.New("the log has no ticket or no plan for this job, for example because its text held a secret")
	}
	return t, p, nil
}
