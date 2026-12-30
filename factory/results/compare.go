package results

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/command"
)

// saved is what `results --json` printed for one version of a workflow.
type saved struct {
	name  string
	jobs  map[string]Job
	cost  Money
	calls int // calls whose price nobody knows, so cost is without them
}

func readSaved(name string) (*saved, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var in struct {
		Jobs  *[]Job `json:"jobs"`
		Roles []Role `json:"roles"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if in.Jobs == nil {
		return nil, fmt.Errorf("%s has no list of jobs, so it is not what results --json prints", name)
	}
	s := &saved{name: name, jobs: map[string]Job{}}
	for _, j := range *in.Jobs {
		if _, twice := s.jobs[j.Key]; twice || j.Key == "" {
			return nil, fmt.Errorf("%s: the job %q has no name or is there twice", name, j.Key)
		}
		if !slices.Contains(Outcomes, j.Outcome) || j.USD < 0 {
			return nil, fmt.Errorf("%s: the job %q has the result %q and the cost %v, which cannot be read", name, j.Key, j.Outcome, j.USD)
		}
		s.jobs[j.Key] = j
		s.cost.add(&j)
	}
	for _, r := range in.Roles {
		s.calls += r.NoPrice
	}
	return s, nil
}

// open says that nobody knows yet what becomes of the job: it works, or it waits for something before its request.
// With requests switched off, as in a replay, a change that passed its checks is all that a job can reach.
func (j Job) open() bool {
	return j.Outcome == Running || j.Outcome == Waiting && j.Step != atMerge && j.Next != noRequest
}

// Past says that the job has a result.
func (j Job) Past() bool { return !j.open() }

// passed says that the job made a change that nothing speaks against: merged and not broken, or a request that
// waits for its merge and has no failed check, or a change that passed its checks while requests are switched
// off. What a person closed did not pass.
func (j Job) passed() bool {
	switch j.Outcome {
	case Good:
		return true
	case Unchecked, Waiting:
		return !j.open() && j.How != Red && !strings.HasPrefix(j.Next, redRequest)
	}
	return false
}

// redRequest is how waits begins the next step of a request with failed checks. ponytail: the JSON says it nowhere
// else; a field of its own is better once something else needs it.
const redRequest = "The checks of the request fail."

// text is the line about one version.
func (s *saved) text() string {
	n := 0
	for _, j := range s.jobs {
		if j.passed() {
			n++
		}
	}
	// The JSON does not say how much of the cost is an estimate, so Money.Mark cannot either.
	line := fmt.Sprintf("%s: %s passed, %.2f US dollars", Plain(s.name), Share(n, len(s.jobs)), s.cost.USD)
	if s.cost.Estimated {
		line += ", in part or in full an estimate that nobody bills"
	}
	if s.cost.Highest {
		line += ", in part the highest possible price"
	}
	if s.calls > 0 {
		line += ", not counting " + plural(s.calls, "call") + " without a price"
	}
	return line
}

// some names a few keys, in order.
func some(keys []string) string {
	slices.Sort(keys)
	more := len(keys) - 3
	s := Plain(strings.Join(keys[:min(3, len(keys))], ", "))
	if more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return s
}

// comparable refuses two sets from which no verdict can come.
func comparable(old, now *saved) error {
	for _, x := range [][2]*saved{{old, now}, {now, old}} {
		var alone, open []string
		for key, j := range x[0].jobs {
			if _, there := x[1].jobs[key]; !there {
				alone = append(alone, key)
			}
			if j.open() {
				open = append(open, key)
			}
		}
		if len(alone) > 0 {
			return fmt.Errorf("the two files are not about the same tickets: only %s has %s", x[0].name, some(alone))
		}
		if len(open) > 0 {
			return fmt.Errorf("%s has tickets without a result yet: %s", x[0].name, some(open))
		}
	}
	return nil
}

// judge says whether the new version is worth a proposal. limit is the most that it may cost; below zero it is
// what the old one cost.
func judge(old, now *saved, least int, limit float64) string {
	won, lost := 0, 0
	for key, j := range now.jobs {
		switch was := old.jobs[key].passed(); {
		case j.passed() && !was:
			won++
		case was && !j.passed():
			lost++
		}
	}
	pairs := fmt.Sprintf("%s passed only with the new version, and %d only with the old one", plural(won, "ticket"), lost)
	most := fmt.Sprintf("%.2f US dollars", limit)
	if limit < 0 {
		limit, most = old.cost.USD, fmt.Sprintf("the %.2f US dollars of the old one", old.cost.USD)
	}
	switch {
	case len(now.jobs) < least:
		return fmt.Sprintf("not enough data: %s, and a comparison needs %d", plural(len(now.jobs), "ticket"), least)
	case won <= lost:
		return "do not propose: the new version does not pass more tickets. " + pairs
	case now.calls > 0:
		return "do not propose: some calls of the new version have no price, so nobody knows whether it costs too much. " + pairs
	case now.cost.USD > limit+1e-9: // the same costs in another order can add up to a little more
		return "do not propose: the new version costs more than " + most + ". " + pairs
	}
	return "propose: the new version passes more tickets and costs no more than " + most + ". " + pairs
}

// compare is `results compare OLD NEW`. It reads two files and nothing else.
func compare(args []string) error {
	fs := flag.NewFlagSet("results compare", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the error says it
	least, limit := fs.Int("min", Few, ""), -1.0
	fs.Func("max-usd", "", func(s string) error {
		x, err := strconv.ParseFloat(s, 64)
		if err != nil || !(x >= 0) || math.IsInf(x, 0) { // this way NaN is refused too
			return errors.New("it must be an amount in US dollars, such as 12.50")
		}
		limit = math.Abs(x) // -0 would be printed
		return nil
	})
	files, err := command.Parse(fs, args)
	if err != nil {
		return err
	}
	if len(files) != 2 {
		return errors.New("usage: results compare OLD.json NEW.json [--max-usd N] [--min N]")
	}
	if *least < Few {
		return fmt.Errorf("--min must be at least %d, because fewer tickets show luck and no gain", Few)
	}
	old, err := readSaved(files[0])
	if err != nil {
		return err
	}
	now, err := readSaved(files[1])
	if err != nil {
		return err
	}
	if err := comparable(old, now); err != nil {
		return err
	}
	fmt.Printf("%s\n%s\n%s.\nThis is an estimate from past tickets. A person decides.\n", old.text(), now.text(), judge(old, now, *least, limit))
	return nil
}
