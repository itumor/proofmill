package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/model"
	"github.com/itumor/proofmill/factory/ports"
)

// listClient asks the providers for their models. The tests replace its transport.
var listClient = model.ListClient()

// lists keeps what the providers said about their models.
type lists struct {
	now  func() time.Time
	wait time.Duration // how long a provider may take

	mu   sync.Mutex
	kept map[string]*answer
}

type answer struct {
	done   chan struct{} // closed when the rest is there
	at     time.Time
	offers []ports.Offer
	err    error // in our own words
}

func newLists() *lists {
	return &lists{now: time.Now, wait: 5 * time.Second, kept: map[string]*answer{}}
}

// old reports whether an answer has to be asked for again: after an hour, and one that failed after a minute.
func (a *answer) old(now time.Time) bool {
	select {
	case <-a.done:
	default:
		return false // somebody asks right now
	}
	if a.err != nil {
		return now.Sub(a.at) >= time.Minute
	}
	return now.Sub(a.at) >= time.Hour
}

// question is what a provider is asked. Equal ones have the same key.
type question struct {
	key string
	ask func(context.Context) ([]ports.Offer, error)
}

// get answers q from what is kept, or asks. With fresh it always asks, unless somebody is asking right now. ctx is
// the life of the panel: a person who leaves the page must not leave a failure behind.
func (l *lists) get(ctx context.Context, q question, fresh bool) *answer {
	l.mu.Lock()
	a := l.kept[q.key]
	if a != nil && !a.old(l.now()) {
		busy := true
		select {
		case <-a.done:
			busy = false
		default:
		}
		if busy || !fresh {
			l.mu.Unlock()
			<-a.done
			return a
		}
	}
	maps.DeleteFunc(l.kept, func(_ string, a *answer) bool { return a.old(l.now()) })
	a = &answer{done: make(chan struct{})}
	l.kept[q.key] = a
	l.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, l.wait)
	defer cancel()
	a.offers, a.err = q.ask(ctx)
	a.at = l.now()
	close(a.done)
	return a
}

// told returns what is kept for the key of a question, without asking anybody.
func (l *lists) told(key string) []ports.Offer {
	l.mu.Lock()
	a := l.kept[key]
	l.mu.Unlock()
	if a == nil || a.old(l.now()) {
		return nil
	}
	select {
	case <-a.done:
		return a.offers
	default:
		return nil
	}
}

// source is where the names of one group in the list of a role come from.
type source struct {
	provider string // empty: the way of the role
	title    string
	from     string // who is asked, for people
	question        // without ask there is only why
	why      error
}

// sources lists the groups for role. Only saved settings count here: a key must never go to an address, and no
// variable may be read, that somebody just typed into the form.
func (s *server) sources(v *visit, c *config.Config, role string) (out []source) {
	name := c.Way(role)
	env := ports.Env{Config: c, Name: name, Settings: c.Feature("model_choice").Settings}
	if w := ports.WayOf(ports.Env{Config: c}, name); w.Offers != nil {
		return []source{{title: w.Title, from: w.Title, question: question{
			key: fmt.Sprintf("way %q %v", name, env.Settings),
			ask: func(ctx context.Context) ([]ports.Offer, error) { return ofWay(ctx, w, env) },
		}}}
	}
	for _, p := range providers() {
		m, there := c.Models[role]
		if !there || m.Provider != p { // another role on the same way may know the server
			m = config.Model{}
			for _, other := range slices.Sorted(maps.Keys(c.Models)) {
				if c.Models[other].Provider == p && c.Way(other) == name {
					m = c.Models[other]
					break
				}
			}
		}
		x := source{provider: p, title: capital(spoken[p])}
		if !model.Lists(p) {
			x.why = errors.New("Proofmill cannot ask " + spoken[p] + " for its models")
		} else if m.Provider != p || !strings.HasPrefix(m.Key, "env:") || m.Key == v.policy.Login.ClientSecret || unset(m.Key) {
			x.why = errors.New("the saved settings have no key for " + spoken[p] + " in a variable that is set for this panel")
		} else {
			x.from = m.Home()
			x.question = question{fmt.Sprintf("%q", []string{p, m.URL, m.Key}), func(ctx context.Context) ([]ports.Offer, error) {
				key, err := config.Secret(m.Key)
				if err != nil {
					return nil, errors.New("its key cannot be read")
				}
				return model.List(ctx, listClient, m, key)
			}}
		}
		out = append(out, x)
	}
	return out
}

// providers lists each provider that a model can have.
func providers() (out []string) {
	for _, p := range config.Pairs() {
		if !slices.Contains(out, p[1]) {
			out = append(out, p[1])
		}
	}
	return out
}

// ofWay asks a way for its own list. The way is code of somebody else: it may hang, panic or put a secret into its error.
func ofWay(ctx context.Context, w ports.Way, env ports.Env) ([]ports.Offer, error) {
	type result struct {
		offers []ports.Offer
		err    error
	}
	broken := errors.New("this way did not hand over its list")
	c := make(chan result, 1)
	go func() {
		r := result{err: broken}
		defer func() {
			if recover() != nil {
				r = result{err: broken}
			}
			c <- r
		}()
		r.offers, r.err = w.Offers(ctx, env)
	}()
	select {
	case r := <-c:
		if r.offers = model.Trim(r.offers); r.err != nil || len(r.offers) == 0 {
			return nil, broken
		}
		return r.offers, nil
	case <-ctx.Done():
		return nil, errors.New("this way did not answer in time")
	}
}

// group is one provider in the list "Name of the model".
type group struct {
	Title   string
	Options []level
	source  source
	offers  []ports.Offer
	why     error // the names are those with a known price, and this says why
}

// groups makes the lists of all roles. Equal servers are asked once, and different ones side by side.
func (s *server) groups(v *visit, c *config.Config, roles []string, fresh bool) map[string][]group {
	all, answers := map[string][]source{}, map[string]*answer{}
	var mu sync.Mutex
	var wait sync.WaitGroup
	asked := map[string]bool{}
	for _, role := range roles {
		all[role] = s.sources(v, c, role)
		for _, x := range all[role] {
			if x.ask == nil || asked[x.key] {
				continue
			}
			asked[x.key] = true
			wait.Go(func() {
				a := s.lists.get(s.life, x.question, fresh)
				mu.Lock()
				defer mu.Unlock()
				answers[x.key] = a
			})
		}
	}
	wait.Wait()
	known := map[string][]ports.Offer{}
	for _, p := range providers() {
		known[p] = model.Priced(c, p)
	}
	out := map[string][]group{}
	for _, role := range roles {
		for _, x := range all[role] {
			why := x.why
			if a := answers[x.key]; x.ask != nil {
				if why = a.err; why == nil {
					out[role] = append(out[role], group{Title: x.title, source: x, offers: a.offers})
					continue
				}
			}
			of := []string{x.provider}
			if x.provider == "" { // the way failed, and it does not say whose models it has
				of = providers()
			}
			for _, p := range of {
				y := x
				y.provider = p
				out[role] = append(out[role], group{Title: capital(spoken[p]) + ", known prices", source: y, offers: known[p], why: why})
			}
		}
	}
	return out
}

// choices are the parts of the form that depend on the list of one role.
type choices struct {
	Groups []group
	Other  string // the name that is not in the list
	Listed bool   // the name is in the list
	From   string // where the list comes from, or why it does not come from the provider
	Price  string // what is missing before a job can use the model
	offer  ports.Offer
}

// choose puts the name of m into the groups of its role. The group of its provider wins over the others.
func choose(c *config.Config, role string, groups []group, m config.Model) (x choices) {
	on := -1
	for i, g := range groups {
		own := g.source.provider == m.Provider || g.source.provider == ""
		if n := slices.IndexFunc(g.offers, func(o ports.Offer) bool { return o.Name == m.Model }); n >= 0 && (on < 0 || own) {
			on = i
			x.offer = ports.Offer{}
			if own {
				x.offer = g.offers[n]
			}
		}
		switch {
		case !own || x.From != "":
		case g.why != nil:
			x.From = "The list shows the models with a known price, because " + g.why.Error() + "."
		default:
			x.From = "The list comes from " + g.source.from + "."
		}
	}
	paid := c.Way(role) == "builtin" // other ways say themselves what a job costs
	for i, g := range groups {
		if len(g.offers) == 0 {
			continue
		}
		g.Options = nil
		for _, o := range g.offers {
			y := level{o.Name, o.Name, i == on && o.Name == m.Model}
			if g.why == nil && paid && !model.HasPrice(c, g.source.provider, o.Name) {
				y.Text += ", no known price"
			}
			g.Options = append(g.Options, y)
		}
		x.Groups = append(x.Groups, g)
	}
	if x.Listed = on >= 0; !x.Listed {
		x.Other = m.Model
	}
	if paid && m.Model != "" && m.Provider != "" && m.Provider != "stub" && !model.HasPrice(c, m.Provider, m.Model) {
		x.Price = "The price of " + m.Model + " is not known. Set it in model_choice.prices of factory.yaml before a job can use this model."
	}
	return x
}

// unreported says that the provider does not know a level for the model, as far as an answer is kept. The form has
// no script, so its list of levels belongs to the model that was chosen when the page was made.
func (s *server) unreported(v *visit, c *config.Config, role string, m config.Model, effort string) string {
	for _, x := range s.sources(v, c, role) {
		if x.ask == nil || x.provider != "" && x.provider != m.Provider {
			continue
		}
		for _, o := range s.lists.told(x.key) {
			if o.Name == m.Model && effort != "" && !slices.Contains(o.Levels([]string{effort}), effort) {
				return fmt.Sprintf("The provider does not name %s as a level of %s, so the %s may fail with it.", effort, m.Model, role)
			}
		}
	}
	return ""
}

// modelName is the name that somebody chose for role n, or typed below "Another name".
func modelName(v *visit, n string) string {
	if name := field(v, "model"+n); name != "" {
		return name
	}
	return field(v, "other"+n)
}
