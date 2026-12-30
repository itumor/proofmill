// Package alarm tells a person outside the panel that a job needs one. It sends a short message to a
// webhook, once for each reason, and again after a day while the reason still holds.
//
// A message holds only fixed words, the project, the job, the result and the station. The words of a ticket,
// a log or a model never leave the factory this way.
package alarm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/results"
)

// Variable names the environment variable with the address of the webhook. Whoever knows the address can
// write to the channel behind it, so it is a secret and no error shows it.
const Variable = "PROOFMILL_ALARM_WEBHOOK"

const (
	again   = 24 * time.Hour   // when a reason that still holds is told once more
	patient = 10 * time.Second // how long one message may take
	longest = 100              // characters of a name in a message
)

// Alarm sends the messages and remembers what it told. Only one goroutine may use it.
type Alarm struct {
	address string
	file    string
	client  *http.Client
	told    map[string]time.Time // by reason
}

// New returns the alarm of a data folder, or nil when address is empty, which means that it is off. When only
// the memory of an earlier process cannot be read, it returns an alarm that works and an error.
func New(data, address string) (*Alarm, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, nil
	}
	if u, err := url.Parse(address); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("%s holds no http or https address, so nobody is told", Variable)
	}
	a := &Alarm{address: address, file: filepath.Join(data, "alarm.json"), told: map[string]time.Time{},
		client: &http.Client{Timeout: patient, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b, err := os.ReadFile(a.file)
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	told := map[string]time.Time{}
	if err == nil {
		err = json.Unmarshal(b, &told)
	}
	if err != nil {
		return a, fmt.Errorf("what was told before cannot be read, so it is told again: %w", err)
	}
	if told != nil { // the file may say null
		a.told = told
	}
	return a, nil
}

// Tell sends one message for each job whose reason was not told in the last 24 hours. jobs is what
// results.Need returns. It ends at the first message that does not arrive, and the next call tries that one again.
func (a *Alarm) Tell(ctx context.Context, jobs []*results.Job, now time.Time) error {
	holds := map[string]bool{}
	var failed, unsaved error
	for _, j := range jobs {
		why := reason(j)
		holds[why] = true
		at, before := a.told[why]
		if failed != nil || before && !old(at, now) {
			continue
		}
		if failed = a.post(ctx, text(j, before)); failed != nil {
			continue
		}
		a.told[why] = now.UTC()
		unsaved = a.save() // at once, because a kill may come before the next message
	}
	// A reason that is gone stays for its day. A job that fails in each round would call each time otherwise.
	gone := false
	for why, at := range a.told {
		if !holds[why] && old(at, now) {
			delete(a.told, why)
			gone = true
		}
	}
	if gone {
		unsaved = a.save()
	}
	return errors.Join(failed, unsaved)
}

// old says whether a day has passed. A time after now comes from a clock that was wrong, and does not count.
func old(at, now time.Time) bool { return now.Sub(at) >= again || at.After(now) }

// Watch tells what need returns, at once and then at each interval, until ctx ends. Nothing that goes wrong
// ends it: say hears of it, once as long as it stays the same.
func (a *Alarm) Watch(ctx context.Context, every time.Duration, need func(now time.Time) ([]*results.Job, error), say func(error)) {
	said := ""
	for {
		err := a.look(ctx, need)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			said = ""
		} else if err.Error() != said {
			said = err.Error()
			say(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (a *Alarm) look(ctx context.Context, need func(time.Time) ([]*results.Job, error)) (err error) {
	defer func() { // a job that nobody thought of must not end the factory
		if p := recover(); p != nil {
			err = errors.New("the look for what needs a person broke off")
		}
	}()
	now := time.Now()
	jobs, err := need(now)
	if err != nil {
		return err
	}
	return a.Tell(ctx, jobs, now)
}

// reason is the same as long as a job needs a person for the same thing.
func reason(j *results.Job) string { return j.Key + "|" + string(j.Outcome) + "|" + j.Step }

// text is the message about a job. Reason, Next, Link and the other fields can hold text of others, so they
// stay out.
func text(j *results.Job, before bool) string {
	needs := "needs a person"
	if before {
		needs = "still needs a person"
	}
	at := ""
	if j.Step != "" {
		at = " at the station " + j.Step
	}
	return fmt.Sprintf("Proofmill: job %s of the project %s %s: %s%s. The panel says why.", name(j.Key), name(j.Project), needs, j.Outcome.Text(), at)
}

// name keeps a name from being read as a link, a mention or a format by the program that shows the message.
func name(s string) string {
	r := []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" .,_-/#()+", r) {
			return r
		}
		return '_'
	}, s))
	if len(r) > longest {
		return string(r[:longest]) + "..."
	}
	return string(r)
}

// post sends one message. The errors of net/http name the address or its host, so they are not passed on.
func (a *Alarm) post(ctx context.Context, text string) error {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.address, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("the address in %s cannot be used", Variable)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if n := net.Error(nil); errors.As(err, &n) && n.Timeout() {
		return errors.New("the webhook did not answer in time, and a later look tries again")
	}
	if err != nil {
		return errors.New("the webhook cannot be reached, and a later look tries again")
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the webhook answered with status %d, and a later look tries again", resp.StatusCode)
	}
	return nil
}

// save writes what was told as a whole or not at all.
func (a *Alarm) save() error {
	b, err := json.Marshal(a.told)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(a.file), ".alarm.json-*")
	if err != nil {
		return fmt.Errorf("what was told cannot be kept, so a restart tells it again: %w", err)
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), a.file)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("what was told cannot be kept, so a restart tells it again: %w", err)
	}
	return nil
}
