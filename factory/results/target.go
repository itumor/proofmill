package results

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/audit"
)

// Budget says whether too many merged tickets of a report broke something. It only informs: no merge, revert or
// setting depends on it.
type Budget struct {
	Target float64 `json:"target"` // the share that a person allows, from 0 to 1
	Broken Part    `json:"broken"` // tickets that broke something or were reverted, of all merged ones
	Enough bool    `json:"enough"` // there are at least Few merged tickets
	Over   bool    `json:"over"`   // never without enough of them
	Healed int     `json:"healed"` // tickets whose checks failed after the merge and passed later; they are not in Broken

	unchecked int
}

// targetFlag adds --target. The result stays below zero when nobody uses it.
func targetFlag(fs *flag.FlagSet) *float64 {
	target := -1.0
	fs.Func("target", "say whether the `share` of merged tickets that broke is over this one, such as 0.05; it stops nothing", func(s string) error {
		x, err := strconv.ParseFloat(s, 64)
		if err != nil || !(x >= 0 && x <= 1) { // this way NaN is refused too
			return errors.New("it must be a share from 0 to 1, such as 0.05 for 5 %")
		}
		target = math.Abs(x) // -0 is no target below zero
		return nil
	})
	return &target
}

// budget compares the merged tickets of r with a target. Without a target, which is one below zero, it is nil.
// jobs and recs are what r was made of.
func (r Report) budget(target float64, jobs []*Job, recs []audit.Record) *Budget {
	if target < 0 {
		return nil
	}
	b := &Budget{Target: target, Broken: Part{Of: r.Merged}, Enough: r.Merged >= Few}
	for _, c := range r.Counts {
		switch c.Outcome {
		case Broke, Reverted:
			b.Broken.N += c.N
		case Unchecked:
			b.unchecked = c.N
		}
	}
	failed := map[string]bool{}
	for _, x := range recs {
		failed[x.Job] = failed[x.Job] || x.Action == "after.broken"
	}
	for _, j := range jobs {
		if failed[j.Key] && (j.Outcome == Good || j.Outcome == Unchecked) && !j.Began.Before(r.Since) && (r.Project == "" || strings.EqualFold(r.Project, j.Project)) {
			b.Healed++
		}
	}
	b.Over = b.Enough && float64(b.Broken.N) > b.Target*float64(b.Broken.Of)+1e-9 // 0.29 times 100 is a little less than 29
	return b
}

func (b *Budget) String() string {
	target := strconv.FormatFloat(b.Target*100, 'g', 4, 64) + " %"
	if !b.Enough {
		return fmt.Sprintf("Broken after the merge: not enough data. %s merged, and a comparison with %s needs %d.", plural(b.Broken.Of, "ticket"), target, Few)
	}
	word := "not over"
	if b.Over {
		word = "over"
	}
	s := fmt.Sprintf("Broken after the merge: %d of %d (%.2f %%), %s the target of %s.", b.Broken.N, b.Broken.Of, 100*float64(b.Broken.N)/float64(b.Broken.Of), word, target)
	switch {
	case b.Healed == 1:
		s += " 1 more failed after the merge and passed later, so it does not count as broken."
	case b.Healed > 1:
		s += fmt.Sprintf(" %d more failed after the merge and passed later, so they do not count as broken.", b.Healed)
	}
	switch {
	case b.unchecked == 1:
		s += " 1 merged ticket was not checked, so more may be broken."
	case b.unchecked > 1:
		s += fmt.Sprintf(" %d merged tickets were not checked, so more may be broken.", b.unchecked)
	}
	return s
}
