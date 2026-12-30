package sandbox

import (
	"cmp"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
)

// pauses holds the usage limits of this process: one for each model of a server. All jobs and routes
// share them, so that the limit that one job met stops the calls of the others too.
var pauses = pauseBook{until: map[pauseKey]pause{}}

type pauseBook struct {
	sync.Mutex
	until map[pauseKey]pause
}

type pauseKey struct{ provider, url, model string }

type pause struct {
	until time.Time
	named bool // by the server; otherwise it is only the time of the next question
}

func keyOf(up *proxy.Upstream, model string) pauseKey {
	return pauseKey{up.Provider, strings.TrimSuffix(up.URL, "/"), cmp.Or(model, up.Model)}
}

// hear takes what an event of a proxy says about the limits of its models.
func (b *pauseBook) hear(up *proxy.Upstream, e proxy.Event) {
	b.Lock()
	defer b.Unlock()
	k := keyOf(up, e.Model)
	switch old := b.until[k]; e.Type {
	case "paused":
		next := pause{e.Until, true}
		if e.Until.IsZero() {
			next = pause{time.Now().Add(ports.PauseInterval), false}
		}
		if next.until.After(old.until) { // a server has several limits, and the last one counts
			b.until[k] = next
		}
	case "usage":
		// The model answers, so a guess is over. A time from the server stays: this call may be older.
		if !old.named && e.Measured && e.InputTokens+e.OutputTokens > 0 {
			delete(b.until, k)
		}
	}
}

// end returns until when a model is paused, or zero.
func (b *pauseBook) end(k pauseKey) time.Time {
	b.Lock()
	defer b.Unlock()
	p := b.until[k]
	if !p.until.After(time.Now()) {
		delete(b.until, k)
		return time.Time{}
	}
	return p.until
}

// soonest returns when the first model of the chain can be asked. A time that is not in the future means now.
func (b *pauseBook) soonest(up *proxy.Upstream) *ports.Pause {
	first := &ports.Pause{Model: up.Model, Until: b.end(keyOf(up, up.Model))}
	for _, e := range up.Next {
		if at := b.end(keyOf(up, e.Model)); at.Before(first.Until) {
			first = &ports.Pause{Model: e.Model, Until: at}
		}
	}
	if first.Until.IsZero() {
		first.Until = time.Now()
	}
	return first
}

// choose puts the models of the chain that are paused behind the others, so that a run starts with one
// that works. It returns the pause when there is none.
func (b *pauseBook) choose(up *proxy.Upstream) error {
	var free, paused []proxy.Entry
	for _, e := range append([]proxy.Entry{{Model: up.Model, Price: up.Price}}, up.Next...) {
		if b.end(keyOf(up, e.Model)).IsZero() {
			free = append(free, e)
		} else {
			paused = append(paused, e)
		}
	}
	if len(free) == 0 {
		return b.soonest(up)
	}
	all := append(free, paused...)
	up.Model, up.Price, up.Next = all[0].Model, all[0].Price, all[1:]
	return nil
}
