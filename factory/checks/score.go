package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

func init() {
	command.All["review-score"] = command.Command{Help: "<folder> [--prompt FILE]: measure the configured reviewer with planted defects, with the prompt in FILE in place of the built-in one", Run: scoreCommand}
	command.All["packs"] = command.Command{Help: "images: list the images that the packs of the config need | settings: the same as plain names for factory.yaml", Run: packsCommand}
}

// reviewCase is one folder with case.yaml and change.diff. Without a defect the change is clean.
type reviewCase struct {
	Title  string `yaml:"title"`
	Body   string `yaml:"body"`
	Defect *struct {
		File string `yaml:"file"`
		From int    `yaml:"from"`
		To   int    `yaml:"to"`
		What string `yaml:"what"`
		// Also names other places in which the same defect can be reported: "file" at any line, or
		// "file:line" for exactly that line.
		Also []string `yaml:"also"`
	} `yaml:"defect"`

	name string
	diff []byte
}

// near is how many lines a finding may be away from the defect.
const near = 5

type Score struct {
	Defects, Found int
	Clean, Alarms  int
	Lines          []string // one for each case
	Usage          contract.Usage
	Model          string // PROVIDER/MODEL
	Prompt         string // the SHA-256 of a prompt that took the place of the built-in one
	Unusable       int    // cases without a usable answer; they count as wrong too
}

// OK asks for 8 of 10 defects and at most 2 false alarms on 10 clean changes.
func (s Score) OK() bool {
	return s.Defects > 0 && s.Clean > 0 && s.Found*10 >= s.Defects*8 && s.Alarms*10 <= s.Clean*2
}

// report is what a person copies: the cases, how the measurement was made, and the score.
func (s Score) report(day time.Time) string {
	cases := s.Defects + s.Clean
	lines := append(slices.Clone(s.Lines), "model: "+s.Model)
	if s.Prompt != "" {
		lines = append(lines, "prompt: sha256 "+s.Prompt)
	}
	lines = append(lines, "date: "+day.UTC().Format(time.DateOnly), "cost: "+cost(s.Usage),
		fmt.Sprintf("no usable answer: %d of %d cases", s.Unusable, cases))
	if s.Unusable > 0 {
		lines = append(lines, "the score may show a broken setup and not the model: repair what the cases without a usable answer name, and measure again")
	}
	lines = append(lines, fmt.Sprintf("found %d of %d defects, %d false alarms on %d clean changes", s.Found, s.Defects, s.Alarms, s.Clean))
	return strings.Join(lines, "\n")
}

// cost says what u cost, and when that is no bill.
func cost(u contract.Usage) string {
	tokens := fmt.Sprintf("%d input and %d output tokens", u.InputTokens, u.OutputTokens)
	if !u.Measured && u.USD == 0 {
		return "not measured, " + tokens
	}
	text := fmt.Sprintf("%.2f US dollars, %s", u.USD, tokens)
	if u.Estimated {
		text += " (estimate, not billed)"
	}
	if !u.Measured {
		text += " (not measured in full: the highest possible price counts for a call that did not say what it used)"
	}
	return text
}

// metered books what each question uses, as a job does. Without a meter the sandbox stops a worker
// after its first call to a model that has a price.
type metered struct {
	ports.Sandbox
	log      *audit.Log
	actor    string
	run, day float64
}

func (m metered) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	// The colon keeps it out of the list of jobs.
	ctx, done := audit.Watch(ctx, m.log, m.actor, "measure:review-score", m.run, m.day)
	defer done()
	if limit := audit.Limit(ctx); limit != nil {
		return ports.Outcome{}, limit
	}
	o, err := m.Sandbox.Run(ctx, r)
	// A missing price cancels the context, and then the sandbox may only say that it was cancelled.
	if limit := audit.Settle(ctx, o.Usage); err == nil || errors.Is(limit, audit.ErrNoPrice) {
		err = limit
	}
	return o, err
}

func readCases(dir string) ([]reviewCase, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*", "case.yaml"))
	if err != nil {
		return nil, err
	}
	var out []reviewCase
	for _, n := range names {
		c := reviewCase{name: filepath.Base(filepath.Dir(n))}
		b, err := os.ReadFile(n)
		if err != nil {
			return nil, err
		}
		d := yaml.NewDecoder(strings.NewReader(string(b)))
		d.KnownFields(true)
		if err := d.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		if c.diff, err = os.ReadFile(filepath.Join(filepath.Dir(n), "change.diff")); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cases in %s", dir)
	}
	return out, nil
}

// score asks the reviewer about every case, in the same way as in a job. A defect counts as found
// only if a serious finding points to it. No usable answer is wrong for both kinds. A model without a
// price is an error and no score: no further case starts, because each would end in the same way.
func score(ctx context.Context, r review, box ports.Sandbox, models ports.Models, dir string) (Score, error) {
	cases, err := readCases(dir)
	if err != nil {
		return Score{}, err
	}
	w, err := models.Worker(r.role())
	if err != nil {
		return Score{}, err
	}
	if writer, err := models.Worker("writer"); err == nil && writer.Model == w.Model {
		return Score{}, fmt.Errorf("the reviewer uses the same model as the writer: %s", w.Model)
	}
	// Without this, a missing image is an answer that is missing in every case.
	if err := box.Ready(ctx, w.Image); err != nil {
		return Score{}, err
	}
	s := Score{Lines: make([]string, len(cases)), Model: w.Model}
	if r.prompt != "" {
		s.Prompt = fmt.Sprintf("%x", sha256.Sum256([]byte(r.prompt)))
	}
	answered := 0
	var noPrice error // of the first case that ended because of it
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, c := range cases {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			mu.Lock()
			stop := noPrice != nil
			mu.Unlock()
			if stop {
				return
			}
			// The name of the case could give the answer away, so the ticket has a number only.
			v, used, err := r.ask(ctx, ports.CheckIn{Ticket: contract.Ticket{Key: fmt.Sprintf("CASE-%d", i+1), Title: c.Title, Body: c.Body, Author: "cases", URL: "file:case"},
				Patch: c.diff, Sandbox: box}, w)
			mu.Lock()
			defer mu.Unlock() // before the slot is free, so that the next case sees noPrice
			if noPrice == nil && errors.Is(err, audit.ErrNoPrice) {
				noPrice = err
			}
			s.Usage = s.Usage.Add(used)
			answered++
			fmt.Fprintf(os.Stderr, "%d of %d cases done\n", answered, len(cases))
			line := ""
			if c.Defect != nil {
				s.Defects++
				hit := slices.ContainsFunc(v.Findings, func(f Finding) bool {
					_, file := names(f.File)
					return f.Severity != "minor" && (slices.Contains(c.Defect.Also, file) || slices.Contains(c.Defect.Also, fmt.Sprintf("%s:%d", file, f.Line)) ||
						(file == c.Defect.File && f.Line >= c.Defect.From-near && f.Line <= c.Defect.To+near))
				})
				if line = "missed: " + c.Defect.What; err == nil && hit {
					s.Found++
					line = "found"
				}
			} else {
				s.Clean++
				if line = "clean"; err != nil || v.Verdict == "reject" || v.serious() > 0 {
					s.Alarms++
					line = "false alarm"
				}
			}
			if err != nil {
				s.Unusable++
				line += " (" + err.Error() + ")"
			}
			for _, f := range v.Findings {
				line += fmt.Sprintf("\n    %s %s:%d: %s", f.Severity, f.File, f.Line, f.Problem)
			}
			s.Lines[i] = clean(c.name + ": " + line)
		})
	}
	wg.Wait()
	if noPrice != nil {
		return Score{}, fmt.Errorf("the price of the model %s is missing, set it in features.model_choice.prices: %w", s.Model, noPrice)
	}
	return s, ctx.Err()
}

func scoreCommand(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("review-score", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the error says it
	var prompt string
	fs.Func("prompt", "", func(file string) error {
		b, err := os.ReadFile(file)
		if err == nil && len(bytes.TrimSpace(b)) == 0 {
			err = errors.New("the file is empty") // the built-in prompt would be measured in its place
		}
		prompt = string(b)
		return err
	})
	dirs, err := command.Parse(fs, args)
	if err != nil {
		return err
	}
	if len(dirs) != 1 {
		return errors.New("review-score needs a folder with cases, and takes --prompt FILE")
	}
	env := ports.Env{Config: e.Config, Route: e.Config.Routes[0], Data: e.Data}
	models, ok, err := ports.One[ports.Models](env, "model_choice")
	if err != nil || !ok {
		return errors.Join(errors.New("model choice is off"), err)
	}
	box, ok, err := ports.One[ports.Sandbox](env, "sandbox")
	if err != nil || !ok {
		return errors.Join(errors.New("the sandbox is off"), err)
	}
	env.Settings = e.Config.Feature("review_agent").Settings
	log := audit.Discard()
	if e.Config.Feature("audit").On {
		if log, err = audit.Open(audit.File(e.Data)); err != nil {
			return err
		}
	}
	box = metered{box, log, e.Actor, e.Config.Limit("usd_per_run"), e.Config.Limit("usd_per_day")}
	s, err := score(ctx, review{env: env, prompt: prompt}, box, models, dirs[0])
	if err != nil {
		return err
	}
	fmt.Println(s.report(time.Now()))
	if !s.OK() {
		return errors.New("the reviewer is not good enough: it needs 8 of 10 defects and at most 2 false alarms")
	}
	fmt.Println("the reviewer is good enough")
	return nil
}

// packsCommand prints the images, because the router never pulls. "settings" prints them as a part of
// factory.yaml without digests: an image that was saved to a file and loaded again has lost its digest.
func packsCommand(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 || args[0] != "images" && args[0] != "settings" {
		return errors.New("usage: packs images | packs settings")
	}
	need, settings := map[string]bool{}, map[string]map[string]string{}
	for _, route := range e.Config.Routes {
		list, err := packs.Load(e.Config.Dir, route.Pack)
		if err != nil {
			return err
		}
		for port, get := range map[string]func(packs.Pack) []string{
			"tests": func(p packs.Pack) (out []string) {
				for _, t := range p.Tests {
					out = append(out, t.Image)
				}
				return
			},
			"deeper_checks": func(p packs.Pack) (out []string) {
				for _, c := range p.Checks {
					for _, s := range c.Steps {
						out = append(out, s.Image)
					}
				}
				return
			},
		} {
			f := e.Config.Feature(port)
			if !f.On {
				continue
			}
			images, err := packs.Images(f.Settings["images"])
			if err != nil {
				return err
			}
			for _, p := range list {
				for _, name := range get(p) {
					if ref, ok := images[name]; ok {
						if settings[port] == nil {
							settings[port] = map[string]string{}
						}
						settings[port][name], _, _ = strings.Cut(ref, "@")
						name = ref
					}
					if name != "" {
						need[name] = true
					}
				}
			}
		}
	}
	if args[0] == "settings" {
		fmt.Println("features:")
		for _, port := range slices.Sorted(maps.Keys(settings)) {
			fmt.Printf("  %s:\n    on: true\n    images:\n", port)
			for _, name := range slices.Sorted(maps.Keys(settings[port])) {
				fmt.Printf("      %s: %q\n", name, settings[port][name])
			}
		}
		return nil
	}
	names := make([]string, 0, len(need))
	for n := range need {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Println(n)
	}
	return nil
}
