// Package quota keeps how much of the limits of a model provider is used: the newest report for each
// provider and window, as it came with a normal job. The numbers come from a server or from a program
// in a sandbox, so they are for people to look at, and the factory decides nothing with them.
package quota

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/config"
)

// Providers and windows of a subscription, as people know them.
const (
	Claude    = "Claude"
	Codex     = "Codex"
	FiveHours = "5 hours"
	Week      = "week"
)

const (
	near    = 80                  // percent from which the first page speaks of a limit
	longest = 32 * 24 * time.Hour // a month; nothing older says anything about now
	maxName = 120
	most    = 200 // files, because the names come from outside
)

// Limit is what a provider reported about one of its limits.
type Limit struct {
	Provider string `json:"provider"`
	Window   string `json:"window,omitempty"`
	// Key marks a limit for a short time, such as a minute, that an API key has. It is no part of a subscription.
	Key   bool      `json:"api_key,omitempty"`
	Used  *float64  `json:"used,omitempty"` // the share from 0 to 1, or nil when it was not reported
	Reset time.Time `json:"reset,omitzero"` // when the window starts again
	Seen  time.Time `json:"seen,omitzero"`  // when this was reported; Save takes the time of the call without it
}

// Reported is false for a provider that is in use and said nothing.
func (l Limit) Reported() bool { return !l.Seen.IsZero() }

// Percent is the used share, rounded down, or -1 when it was not reported.
func (l Limit) Percent() int {
	if l.Used == nil {
		return -1
	}
	return int(*l.Used*100 + 1e-9)
}

// Over reports whether the window started again after the report, so that its share is an old one.
func (l Limit) Over(now time.Time) bool { return !l.Reset.IsZero() && !l.Reset.After(now) }

// check cleans the names and refuses what cannot be true. now is the time of the reader.
func (l *Limit) check(now time.Time) error {
	l.Provider, l.Window = name(l.Provider), name(l.Window)
	l.Reset, l.Seen = l.Reset.UTC(), l.Seen.UTC()
	switch {
	case l.Provider == "" || l.Window == "":
		return errors.New("a limit needs the name of its provider and of its window")
	case l.Used == nil && l.Reset.IsZero():
		return errors.New("a limit needs the share that is used or the time when it starts again")
	case l.Used != nil && !(*l.Used >= 0 && *l.Used <= 1): // also NaN
		return errors.New("the used share of a limit must be between 0 and 1")
	case l.Seen.IsZero() || l.Seen.After(now.Add(5*time.Minute)):
		return errors.New("a limit cannot be seen in the future")
	case !l.Reset.IsZero() && (l.Reset.Before(l.Seen.Add(-time.Hour)) || l.Reset.After(l.Seen.Add(longest))):
		return errors.New("the time when a limit starts again is not possible")
	}
	return nil
}

// name makes one short line without a sign that changes how the text around it looks.
func name(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if !unicode.IsSpace(r) && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar) {
			return -1
		}
		return r
	}, s)), " ")
	r := []rune(s)
	return string(r[:min(len(r), maxName)])
}

func folder(data string) string { return filepath.Join(data, "quota") }

// Save writes a report to the data folder of the factory, where it takes the place of the one before for
// the same provider and window. Any provider may call it, and no job depends on its error.
// ponytail: no lock, so of two reports at the same moment the older one can win until the next one comes.
func Save(data string, l Limit) error {
	now := time.Now()
	if l.Seen.IsZero() {
		l.Seen = now
	}
	if err := l.check(now); err != nil {
		return err
	}
	if data == "" {
		return errors.New("there is no data folder")
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %t", l.Provider, l.Window, l.Key))
	file := filepath.Join(folder(data), hex.EncodeToString(sum[:8])+".json")
	old, err := read(file, now)
	if err == nil && (old.Seen.After(l.Seen) || l.Used == nil && old.Used != nil && old.Reset.Equal(l.Reset)) { // a share is not lost to a report without one
		return nil
	}
	if err != nil {
		if err := room(folder(data), now); err != nil {
			return err
		}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(folder(data), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(folder(data), ".part-*") // with mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), file)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// room removes files that nobody shows any more, and refuses a new one when there are too many.
func room(dir string, now time.Time) error {
	list, _ := os.ReadDir(dir) // a folder that cannot be read refuses the file as well
	n := 0
	for _, e := range list {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > longest {
			os.Remove(filepath.Join(dir, e.Name()))
		} else {
			n++
		}
	}
	if n >= most {
		return fmt.Errorf("there are %d limits already", n)
	}
	return nil
}

func read(file string, now time.Time) (l Limit, err error) {
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err == nil {
		err = l.check(now)
	}
	return l, err
}

// Newest returns the newest report for each provider and window. A file that cannot be right counts as
// no report.
func Newest(data string, now time.Time) (out []Limit, err error) {
	list, err := os.ReadDir(folder(data))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range list {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if l, err := read(filepath.Join(folder(data), e.Name()), now); err == nil && now.Sub(l.Seen) < longest {
			out = append(out, l)
		}
	}
	return out, nil
}

// All is Newest with an entry for each provider in use that reported nothing: Claude and Codex as
// subscriptions, and each model that the settings reach with an API key.
func All(data string, c *config.Config, now time.Time) ([]Limit, error) {
	out, err := Newest(data, now)
	if err != nil {
		return nil, err
	}
	want := []Limit{{Provider: Claude}, {Provider: Codex}}
	for role, m := range c.Models {
		if m.Provider != "stub" && c.Way(role) == "builtin" {
			want = append(want, Limit{Provider: Model(m.Provider, m.Model), Key: true})
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(out, func(l Limit) bool { return l.Provider == w.Provider && l.Key == w.Key }) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b Limit) int {
		if a.Key != b.Key {
			return map[bool]int{false: -1, true: 1}[a.Key]
		}
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Window, b.Window))
	})
	return out, nil
}

// Model names what an API key reaches. Each model has limits of its own there.
func Model(provider, model string) string { return name(provider + "/" + model) }

// Near returns the limits of subscriptions that are used up to 80 % or more now. An API key is often
// there for some seconds, which is no news.
func Near(all []Limit, now time.Time) (out []Limit) {
	for _, l := range all {
		current := !l.Over(now) && (!l.Reset.IsZero() || now.Sub(l.Seen) < time.Hour)
		if !l.Key && current && l.Percent() >= near {
			out = append(out, l)
		}
	}
	return out
}

// FromHeaders reads the limits in an answer of the API of Anthropic or OpenAI, with the time at which
// each one is full again. It returns none for a server that sends no such headers.
func FromHeaders(provider string, h http.Header, now time.Time) (out []Limit) {
	add := func(window, limit, remaining, reset string) {
		most, err := strconv.ParseInt(h.Get(limit), 10, 64)
		left, err2 := strconv.ParseInt(h.Get(remaining), 10, 64)
		if err != nil || err2 != nil || most <= 0 || left < 0 || left > most {
			return
		}
		used := 1 - float64(left)/float64(most)
		l := Limit{Provider: provider, Window: window, Key: true, Used: &used, Seen: now}
		if at, err := time.Parse(time.RFC3339, h.Get(reset)); err == nil { // Anthropic
			l.Reset = at
		} else if d, err := time.ParseDuration(h.Get(reset)); err == nil { // OpenAI, such as 6m0s
			l.Reset = now.Add(d)
		}
		if l.check(now) == nil {
			out = append(out, l)
		}
	}
	for _, k := range []string{"requests", "tokens", "input-tokens", "output-tokens"} {
		p := "anthropic-ratelimit-" + k
		add(strings.ReplaceAll(k, "-", " "), p+"-limit", p+"-remaining", p+"-reset")
	}
	for _, k := range []string{"requests", "tokens", "project-tokens"} {
		add(strings.ReplaceAll(k, "-", " "), "x-ratelimit-limit-"+k, "x-ratelimit-remaining-"+k, "x-ratelimit-reset-"+k)
	}
	return out
}

// windows are the names that Claude Code gives to the limits of a subscription. Another name is passed
// over, because a worker can write any number of them.
var windows = map[string]string{"five_hour": FiveHours, "seven_day": Week, "seven_day_opus": "week, Opus", "seven_day_sonnet": "week, Sonnet", "overage": "extra usage"}

// claudeWindow is what Claude Code says about one window: in the event itself, and for each name in
// unifiedWindows.
type claudeWindow struct {
	Status string   `json:"status"`
	Used   *float64 `json:"utilization"`
	Reset  int64    `json:"resetsAt"` // seconds
}

// LimitsFromClaudeCode reads the event rate_limit_event, one line of the output stream-json of Claude
// Code. Older versions tell of one window, which rateLimitType names, and newer ones of several in
// unifiedWindows. The named window comes first, and a share in unifiedWindows counts before the one in
// the event itself. A window that cannot be right is left out and costs no other one.
func LimitsFromClaudeCode(line []byte, now time.Time) (out []Limit) {
	var e struct {
		Type string          `json:"type"`
		Info json.RawMessage `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "rate_limit_event" {
		return nil
	}
	// Each part is read for itself, so that a wrong type in one does not lose the others.
	var info struct {
		Window  json.RawMessage `json:"rateLimitType"`
		Unified json.RawMessage `json:"unifiedWindows"`
	}
	if json.Unmarshal(e.Info, &info) != nil {
		return nil
	}
	var named string
	var unified map[string]json.RawMessage
	_ = json.Unmarshal(info.Window, &named)    // without a name there is no named window
	_ = json.Unmarshal(info.Unified, &unified) // an older version has none

	add := func(key string) {
		var w claudeWindow
		if raw, ok := unified[key]; ok && json.Unmarshal(raw, &w) != nil {
			return
		}
		if key == named {
			var old claudeWindow
			err := json.Unmarshal(e.Info, &old)
			switch {
			case w.Used != nil && err == nil:
				w.Reset = cmp.Or(w.Reset, old.Reset)
			case w.Used == nil && err != nil:
				return
			case w.Used == nil:
				w.Used, w.Reset = old.Used, cmp.Or(old.Reset, w.Reset)
				if old.Status == "rejected" {
					w.Status = old.Status
				}
			}
		}
		l := Limit{Provider: Claude, Window: windows[key], Used: w.Used, Seen: now}
		if w.Reset != 0 {
			l.Reset = time.Unix(w.Reset, 0)
		}
		if l.Used == nil && w.Status == "rejected" { // the provider refuses calls because nothing is left
			l.Used = new(1.0)
		}
		if l.check(now) == nil {
			out = append(out, l)
		}
	}
	if windows[named] != "" {
		add(named)
	}
	for _, key := range slices.Sorted(maps.Keys(windows)) {
		if _, ok := unified[key]; ok && key != named {
			add(key)
		}
	}
	return out
}

// FromClaudeCode returns the first limit of LimitsFromClaudeCode.
func FromClaudeCode(line []byte, now time.Time) (l Limit, ok bool) {
	if all := LimitsFromClaudeCode(line, now); len(all) > 0 {
		return all[0], true
	}
	return l, false
}
