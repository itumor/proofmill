package checks

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/plan/ask"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

//go:embed review.md
var reviewPrompt string

// survivorsPrompt goes behind it when mistakes that a program planted were not noticed.
const survivorsPrompt = `
## Where the tests are weak

` + "`survivors.txt`" + ` lists small mistakes that a program planted into the added lines, one at a time and
only in a copy: "file:line: the expression as it is -> the planted mistake". The checks of the plan passed
with each of them, so they do not show that these places are right. Look at each place with care, because
nothing else did. The planted mistakes are not in the change, and a weak test alone is no defect: report a
finding only when the change itself is wrong there.
`

func init() {
	ports.Register("review_agent", "builtin", func(e ports.Env) (ports.Check, error) {
		p, err := packs.Load(e.Config.Dir, e.Route.Pack)
		return review{env: e, packs: p}, err
	})
}

// review asks another model than the writer's, in a new session. It sees the ticket and the diff, and after a solved
// merge conflict also what was approved before.
type review struct {
	env    ports.Env
	packs  []packs.Pack
	prompt string // in place of the built-in text; only a measurement sets it
}

// Finding is one defect that a reviewer reports.
type Finding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Problem  string `json:"problem"`
}

type verdict struct {
	Verdict  string    `json:"verdict"`
	Findings []Finding `json:"findings"`
}

func (v verdict) serious() (n int) {
	for _, f := range v.Findings {
		if f.Severity != "minor" {
			n++
		}
	}
	return
}

func (r review) role() string {
	if role, _ := r.env.Settings["model"].(string); role != "" {
		return role
	}
	return "reviewer"
}

func (r review) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	w, err := in.Models.Worker(r.role())
	if err != nil {
		_, asked := r.env.Config.Features["review_agent"]
		// A model that is there and cannot be used is a mistake in the config, not a missing model.
		if _, set := r.env.Config.Models[r.role()]; !asked && !set {
			return []contract.Evidence{{Name: "review", Result: "skipped", Summary: "no model has the role " + r.role()}}, contract.Usage{}, nil
		}
		return nil, contract.Usage{}, ports.Final(fmt.Errorf("the review has no model: %w", err))
	}
	if w.Model == in.WriterModel {
		return nil, contract.Usage{}, ports.Final(fmt.Errorf("the reviewer uses the same model as the writer: %s", w.Model))
	}
	v, used, err := r.ask(ctx, in, w)
	if err != nil {
		return nil, used, err
	}
	said, more, err := r.again(ctx, in, w, &v)
	used = used.Add(more)
	if err != nil {
		return nil, used, err
	}
	e := contract.Evidence{Name: "review", Result: "passed", Summary: fmt.Sprintf("%s: %s, %d findings", w.Model, v.Verdict, len(v.Findings))}
	var changed map[string]bool
	mark, _ := r.env.Settings["unverified"].(bool)
	if mark {
		diff, err := seen(ctx, in)
		if err != nil {
			return nil, used, err
		}
		changed = diffFiles(diff)
	}
	unverified, inside := 0, 0    // inside counts the serious findings that are not unverified
	var log, last strings.Builder // last is the end of the log, which stays when the log is cut
	count := map[opinion]int{}
	items := make([]Finding, 0, len(v.Findings))
	for i, f := range v.Findings {
		count[said[i]]++
		log, file, end := &log, f.File, ""
		switch said[i] {
		case agreed:
			end = " (a second review agreed)"
		case doubted:
			log, file, end = &last, strings.Join(strings.Fields(file), " "), ports.Doubted // the router reads this line
		}
		if mark && said[i] != agreed && outside(f.File, changed) { // what two reviews see counts
			unverified++
			log.WriteString("unverified ")
		} else if f.Severity != "minor" {
			inside++
		}
		items = append(items, Finding{File: clean(f.File), Line: f.Line, Severity: clean(f.Severity), Problem: clean(f.Problem)})
		fmt.Fprintf(log, "%s %s:%d: %s%s\n", f.Severity, file, f.Line, strings.Join(strings.Fields(f.Problem), " "), end)
	}
	if n := count[agreed]; n > 0 {
		e.Summary += fmt.Sprintf(", %d confirmed by a second review", n)
	}
	if n := count[doubted]; n > 0 {
		e.Summary += fmt.Sprintf(", %d only minor because a second review did not agree", n)
	}
	e.Log = clean(log.String() + last.String())
	list, err := json.Marshal(items)
	if err != nil {
		return nil, used, fmt.Errorf("the findings of the review: %w", err)
	}
	e.Findings = string(list)
	if v.Verdict == "reject" || v.serious() > 0 {
		e.Result = "failed"
	}
	if unverified > 0 {
		e.Summary += fmt.Sprintf(", %d unverified: not on a file of the diff", unverified)
		// A reject with only minor findings stays failed.
		if inside == 0 && (v.serious() > 0 || e.Result == "passed") {
			e.Result = "skipped"
			e.Summary += ", a person has to decide"
		}
	}
	e.Summary = clean(e.Summary)
	return []contract.Evidence{e}, used, nil
}

// seen is the change as the reviewer gets it.
func seen(ctx context.Context, in ports.CheckIn) ([]byte, error) {
	diff := in.Patch
	if in.Clone != "" {
		var err error
		if diff, err = textDiff(ctx, in.Clone); err != nil {
			return nil, err
		}
	}
	return bytes.ReplaceAll(diff, []byte{0}, nil), nil
}

// diffFiles names every file of a diff from git, also a deleted, empty or binary one. Each line of
// content starts with a mark, so a line that starts with one of these words is a header.
func diffFiles(diff []byte) map[string]bool {
	files := map[string]bool{}
	for _, l := range strings.Split(string(diff), "\n") {
		if both, ok := strings.CutPrefix(l, "diff --git "); ok {
			// "a/x b/x", the same name twice. A renamed file has its names in lines of their own.
			half := len(both) / 2
			if len(both)%2 == 0 {
				continue
			}
			was, now := unquote(both[:half]), unquote(both[half+1:])
			if name, ok := strings.CutPrefix(now, "b/"); ok && was == "a/"+name {
				files[name] = true
			}
			continue
		}
		for _, head := range []string{"rename from ", "rename to ", "copy from ", "copy to "} {
			if name, ok := strings.CutPrefix(l, head); ok {
				files[unquote(name)] = true
			}
		}
	}
	return files
}

// unquote undoes the quotes that git puts around a name with unusual characters.
func unquote(name string) string {
	if strings.HasPrefix(name, "\"") {
		if u, err := strconv.Unquote(name); err == nil {
			return u
		}
	}
	return name
}

// outside reports whether a finding names a file that is not in the diff. A finding without the name
// of a file is not outside. A repo can have a folder a/ or b/, so the name counts as it is, too.
func outside(file string, changed map[string]bool) bool {
	file, short := names(file)
	return short != "" && file != "/dev/null" && !changed[file] && !changed[short]
}

// names reads the file name of a finding, which can look as in the diff: once as it is and once
// without the a/ or b/ of a diff.
func names(file string) (full, short string) {
	full = strings.TrimPrefix(unquote(strings.TrimSpace(file)), "./")
	for _, side := range []string{"a/", "b/"} {
		if name, ok := strings.CutPrefix(full, side); ok {
			return full, name
		}
	}
	return full, full
}

func (r review) ask(ctx context.Context, in ports.CheckIn, w ports.Worker) (v verdict, used contract.Usage, err error) {
	dir, remove, err := scratch.Dir("proofmill-review-")
	if err != nil {
		return v, used, err
	}
	defer remove()
	diff, err := seen(ctx, in)
	if err != nil {
		return v, used, err
	}
	if err := os.WriteFile(filepath.Join(dir, "change.diff"), diff, 0o600); err != nil {
		return v, used, err
	}
	prompt := cmp.Or(r.prompt, reviewPrompt)
	if left := survivors(in.Before); left != "" {
		if err := os.WriteFile(filepath.Join(dir, "survivors.txt"), []byte(left), 0o600); err != nil {
			return v, used, err
		}
		prompt += survivorsPrompt
	}
	if in.Approved != nil {
		if err := earlier(dir, in.Approved); err != nil {
			return v, used, err
		}
		prompt += approvedPrompt
	}
	used, err = ask.Do(ctx, ask.Question{Sandbox: in.Sandbox, Worker: w, Role: r.role(), Ticket: in.Ticket, Dir: dir,
		Prompt: prompt + packs.Text(r.packs, "review"), Answer: "review.json",
		Limits: r.env.Config.WorkerLimits(),
		Take: func(b []byte) error {
			v = verdict{}
			if err := ask.JSON(b, &v); err != nil {
				return err
			}
			if v.Verdict == "" || v.Findings == nil {
				return errors.New("the verdict or the list of findings is missing")
			}
			if v.Verdict == "reject" && len(v.Findings) == 0 {
				return errors.New("a rejection needs a finding")
			}
			return contract.Validate("review_agent", "status.out", map[string]any{"state": "succeeded", "verdict": v.Verdict, "findings": v.Findings})
		}})
	return v, used, err
}
