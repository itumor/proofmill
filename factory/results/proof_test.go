package results

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

const (
	head       = "1111111111111111111111111111111111111111"
	asked      = `plan {"plan":{"changes":[{"repo":"a/app"}],"acceptance_checks":[{"name":"sorted by name","command":"sh a.sh"},{"name":"empty list","command":"sh b.sh"}]},"ticket":{"title":"Sort the list","body":"Intro\r\n- [ ] The list is SORTED by name\r\n- [ ] an empty list prints nothing\r\n- [x] done before\r\n"}}`
	sorted     = `{"name":"plan: sorted by name","result":"passed","summary":"exit code 0, before the change 1"}`
	empty      = `{"name":"plan: empty list","result":"passed","summary":"exit code 0, before the change 2"}`
	units      = `{"name":"go: tests","result":"passed","summary":"9 tests passed, before the change 7"}`
	reviewOK   = `{"name":"review","result":"passed","summary":"some:model-1: approve, 0 findings"}`
	judged     = `round {"repo":"a/app","round":0,"refused":"","evidence":[{"name":"patch","result":"passed","summary":"1 files"},` + sorted + `,` + empty + `,` + units + `,` + reviewOK + `]}`
	green      = `ci {"repo":"a/app","round":0,"head":"` + head + `","ci":"passed"}`
	atOnce     = `autonomy.opened {"repo":"a/app","id":"1","level":"auto_now","head":"` + head + `"}`
	gate       = `gate.merge {"allow":true,"reason":"level auto_now: the factory merges"}`
	tryMerge   = `autonomy.merging {"repo":"a/app","id":"1","head":"` + head + `","reasons":["every check of the factory passed"]}`
	wasMerged  = `autonomy.outcome {"repo":"a/app","id":"1","head":"` + head + `","merged":true}`
	stayedWell = `after.healthy {"repo":"a/app","commit":"2222222222222222222222222222222222222222","link":"https://ci/1"}`
)

// story is a job of which the log proves everything.
var story = []string{start, asked, allowed, judged, green, atOnce, gate, opened, tryMerge, wasMerged, merged, stayedWell}

// told is the story with some lines changed: a pair of the old and the new line. An empty new line is left out.
func told(pairs ...string) []string {
	out := slices.Clone(story)
	for i := 0; i < len(pairs); i += 2 {
		at := slices.Index(out, pairs[i])
		if at < 0 {
			panic("the story has no line " + pairs[i])
		}
		out[at] = pairs[i+1]
	}
	return slices.DeleteFunc(out, func(l string) bool { return l == "" })
}

func proved(t *testing.T, lines ...string) *Proof {
	t.Helper()
	p, err := Prove(tape("a-app-1", lines...), "a-app-1")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProofProven(t *testing.T) {
	p := proved(t, story...)
	if p.Verdict != FullyProven || len(p.Gaps)+len(p.Reasons) > 0 {
		t.Fatalf("%s: %q %+v", p.Verdict, p.Reasons, p.Gaps)
	}
	if len(p.Checklist) != 2 || len(p.Checklist[0].Checks) != 1 {
		t.Fatalf("%+v", p.Checklist)
	}
	c := p.Checklist[0].Checks[0]
	if p.Checklist[0].Line != "The list is SORTED by name" || c.Name != "sorted by name" || c.Result != "passed" || *c.Before != 1 || *c.After != 0 || c.Commit != head {
		t.Errorf("%+v", p.Checklist[0])
	}
	if len(p.Other) != 2 || p.Other[1].Name != "go: tests" {
		t.Errorf("%+v", p.Other)
	}
	l := p.Repos[0]
	if l.Review.Model != "some:model-1" || l.CI.State != "passed" || l.Merge.By != "the factory" || !slices.Equal(l.Merge.Why, []string{"every check of the factory passed"}) ||
		l.Branch.State != "healthy" || l.Request != url {
		t.Errorf("%+v", l)
	}

	// A person merged, and the gates say why a person had to.
	p = proved(t, told(tryMerge, "", merged, strings.Replace(merged, `"state":"merged"`, `"state":"merged","merged_by":"ann"`, 1))...)
	if l := p.Repos[0]; p.Verdict != FullyProven || l.Merge.By != "ann" || !slices.Equal(l.Merge.Why, []string{"level auto_now: the factory merges"}) {
		t.Errorf("%s %+v %+v", p.Verdict, p.Gaps, l)
	}
	// An update that was given up changes nothing, also when it was tried twice.
	found, kept := `conflict.found {"repo":"a/app"}`, `conflict.kept {"repo":"a/app"}`
	other := `round {"repo":"a/app","round":1,"evidence":[]}`
	lines := slices.Insert(slices.Clone(story), slices.Index(story, tryMerge), found, other, found, kept)
	if p = proved(t, lines...); p.Verdict != FullyProven {
		t.Errorf("%s %q %+v", p.Verdict, p.Reasons, p.Gaps)
	}
	// A refused round after it is no new proof.
	lines = slices.Insert(slices.Clone(story), slices.Index(story, green), `round {"repo":"a/app","round":1,"refused":"refused: x","evidence":[]}`)
	if p = proved(t, lines...); p.Verdict != FullyProven {
		t.Errorf("%s %q %+v", p.Verdict, p.Reasons, p.Gaps)
	}
}

func TestProofGaps(t *testing.T) {
	skip := func(e string) string {
		return strings.Replace(judged, e, strings.Replace(strings.Replace(e, `"passed"`, `"skipped"`, 1), "exit code", "says nothing: exit code", 1), 1)
	}
	for name, c := range map[string]struct {
		lines      []string
		kind, text string
	}{
		"a skipped check of the plan": {told(judged, skip(empty)), SkippedCheck, `"empty list" in a/app was skipped`},
		"a skipped test":              {told(judged, skip(units)), SkippedCheck, `"go: tests"`},
		"a skipped review":            {told(judged, skip(reviewOK)), SkippedCheck, "the review"},
		"a line without a check":      {told(asked, strings.Replace(asked, `- [x] done`, `- [ ] done`, 1)), LineNoCheck, `"done before"`},
		"nobody looked":               {told(stayedWell, ""), UncheckedMerge, "nobody looked"},
		"no checks on the branch":     {told(stayedWell, `after.unchecked {"repo":"a/app","reason":"there are no checks"}`), UncheckedMerge, "there are no checks"},
		"broken before the merge":     {told(stayedWell, `after.unclear {"repo":"a/app","reason":"it failed before too"}`), UncheckedMerge, "failed before too"},
		"passed before the change":    {told(judged, strings.Replace(judged, "exit code 0, before the change 2", "exit code 0, before the change 0", 1)), PassedBefore, "passed before the change too"},
		"its CI broke and healed":     {append(told(stayedWell, `autonomy.main {"repo":"a/app","id":"1","ci":"failed"}`), `after.healthy {"repo":"a/app","signals":[{"kind":"pipeline","ok":true}]}`), BrokeBefore, "healthy again"},
		"broke and healed":            {append(told(stayedWell, `after.broken {"repo":"a/app"}`), stayedWell), BrokeBefore, "healthy again"},
		"a draft that takes it back":  {append(told(), `revert {"reverts":[{"url":"https://forge.example/2"}]}`), OpenRevert, "https://forge.example/2"},
		"no text of the ticket":       {told(asked, asked[:strings.Index(asked, `,"ticket"`)]+"}"), NotInLog, "text of the ticket"},
		"no checklist":                {told(asked, strings.ReplaceAll(asked, "- [ ]", "-")), NotInLog, "no open checklist line"},
		"a check without a result":    {told(judged, strings.Replace(judged, empty+",", "", 1)), NotInLog, `no result of check "empty list"`},
		"no result before":            {told(judged, strings.Replace(judged, "exit code 0, before the change 2", "fine", 1)), NotInLog, "before the change"},
		"no review":                   {told(judged, strings.Replace(judged, ","+reviewOK, "", 1)), NotInLog, "no review"},
		"no model":                    {told(judged, strings.Replace(judged, "some:model-1: approve, 0 findings", "good", 1)), NotInLog, "which model"},
		"no CI in the log":            {told(green, ""), NotInLog, "how the CI"},
		"a repo without a CI":         {told(green, strings.Replace(green, `"passed"`, `"none"`, 1)), NoGreenCI, `"none"`},
		"a CI of another commit":      {told(green, `ci {"repo":"a/app","head":"333","ci":"passed"}`), OtherCommit, "ran for commit 333"},
		"no checked commit":           {told(green, `ci {"repo":"a/app","ci":"passed"}`, atOnce, ""), NotInLog, "which commit was checked"},
		"a push after the checks":     {told(wasMerged, strings.Replace(wasMerged, head, "444", 1)), OtherCommit, "commit 444 was merged"},
		"no merged commit":            {told(wasMerged, "", tryMerge, ""), NotInLog, "which commit of the request"},
		"nobody knows who merged":     {told(tryMerge, ""), NotInLog, "who merged"},
		"nobody knows why":            {told(tryMerge, `autonomy.merging {"repo":"a/app","id":"1","head":"`+head+`"}`, gate, ""), NotInLog, "why the merge"},
	} {
		t.Run(name, func(t *testing.T) {
			p := proved(t, c.lines...)
			if p.Verdict != PartlyProven || !slices.ContainsFunc(p.Gaps, func(g Gap) bool { return g.Kind == c.kind && strings.Contains(g.Text, c.text) }) {
				t.Errorf("%s: %q %+v", p.Verdict, p.Reasons, p.Gaps)
			}
			var b bytes.Buffer
			if err := p.Text(&b); err != nil || !strings.Contains(b.String(), "verdict: partly proven\ngaps: ") || !strings.Contains(b.String(), c.kind+": ") {
				t.Errorf("%v\n%s", err, b.String())
			}
		})
	}
	// Each repo of a plan needs its own proof.
	two := proved(t, told(asked, strings.Replace(asked, `{"repo":"a/app"}`, `{"repo":"a/app"},{"repo":"a/lib"}`, 1))...)
	if two.Verdict != PartlyProven || len(two.Repos) != 2 || len(two.Checklist[0].Checks) != 2 || two.Checklist[0].Checks[1].Result != unrecorded {
		t.Errorf("%s %+v", two.Verdict, two.Checklist)
	}
}

func TestProofNotProven(t *testing.T) {
	fail := func(e string) string {
		return strings.Replace(judged, e, strings.Replace(e, `"passed"`, `"failed"`, 1), 1)
	}
	for name, c := range map[string]struct {
		lines []string
		says  string
	}{
		"no plan":                          {[]string{start, `job.refused {"result":{"reason":"no plan"}}`}, "not show that the change is merged"},
		"not merged":                       {story[:8], "not show that the change is merged"},
		"closed":                           {told(tryMerge, "", wasMerged, "", stayedWell, "", merged, `request.state {"repo":"a/app","url":"`+url+`","state":"closed"}`), "closed without a merge"},
		"a failed check":                   {told(judged, fail(empty)), `"empty list" in a/app failed`},
		"a failed review":                  {told(judged, fail(reviewOK)), "the review in a/app failed"},
		"a failed CI":                      {told(green, strings.Replace(green, `"passed"`, `"failed"`, 1)), "the CI of the request in a/app failed"},
		"only names checked":               {told(judged, `round {"repo":"a/app","evidence":[{"name":"patch","result":"passed"},`+reviewOK+`]}`), "no check that passed"},
		"no evidence":                      {told(judged, ""), "no check that passed"},
		"for an older plan":                {append(told(), asked), "no check that passed"},
		"the branch broke":                 {told(stayedWell, `after.broken {"repo":"a/app","signals":[{"kind":"pipeline","ok":false,"detail":"test failed"}]}`), "broke after the merge: pipeline: test failed"},
		"its CI broke, and a page is well": {append(told(stayedWell, `autonomy.main {"repo":"a/app","id":"1","ci":"failed"}`), `after.healthy {"repo":"a/app","signals":[{"kind":"http","ok":true}]}`), "broke after the merge"},
		"its CI broke, and nobody knows":   {append(told(stayedWell, `autonomy.main {"repo":"a/app","id":"1","ci":"failed"}`), `after.unclear {"repo":"a/app","reason":"no answer"}`), "broke after the merge"},
		"its CI broke":                     {told(stayedWell, `autonomy.main {"repo":"a/app","id":"1","ci":"failed"}`), "broke after the merge"},
		"taken back":                       {append(told(), `autonomy.revert {}`), "taken back"},
	} {
		t.Run(name, func(t *testing.T) {
			p := proved(t, c.lines...)
			if p.Verdict != NotProven || !strings.Contains(strings.Join(p.Reasons, "\n"), c.says) {
				t.Errorf("%s: %q %+v", p.Verdict, p.Reasons, p.Gaps)
			}
		})
	}
	if p, err := Prove(tape("a-app-1", story...), "1"); err == nil || !strings.Contains(err.Error(), "did you mean a-app-1?") {
		t.Errorf("%+v %v", p, err)
	}
}

// logged writes the lines to the audit log of a new data folder.
func logged(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tape("a-app-1", lines...) {
		if _, err := log.Append("me", r.Action, r.Job, r.Detail); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// page is what `proofmill proof` prints.
func page(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = old }()
	failed := command.All["proof"].Run(t.Context(), command.Env{Data: dir, Config: cfg}, args)
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func TestProofChangedRecord(t *testing.T) {
	dir := logged(t, told(judged, strings.Replace(judged, `"passed"`, `"skipped"`, 1))...)
	b, err := os.ReadFile(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(b, []byte("\n"))
	for name, bad := range map[string][]byte{
		"changed": bytes.Replace(b, []byte("skipped"), []byte("passed"), 1),
		"removed": bytes.Join(slices.Delete(slices.Clone(lines), 3, 4), nil),
	} {
		if bytes.Equal(bad, b) {
			t.Fatalf("%s: the log is the same", name)
		}
		if err := os.WriteFile(audit.File(dir), bad, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"a-app-1"}, {"a-app-1", "--json"}} {
			if out, err := page(t, dir, args...); err == nil || !strings.Contains(err.Error(), "record 4 "+name) || out != "" {
				t.Errorf("%s %q: %v\n%s", name, args, err, out)
			}
		}
	}
}

func TestProofCommand(t *testing.T) {
	dir := logged(t, told(asked, strings.Replace(asked, "Sort the list", `Sort\u001b[2J`, 1))...)
	out, err := page(t, dir, "a-app-1")
	if err != nil || !strings.HasPrefix(out, "audit log: intact, 12 records") || strings.Contains(out, "\x1b") {
		t.Errorf("%v\n%s", err, out)
	}
	for _, want := range []string{"verdict: proven\n", "- The list is SORTED by name", "before the change: exit code 1, after: exit code 0", "commit: " + head,
		"model: some:model-1", "CI: passed", "merge: by the factory", "allowed: every check of the factory passed", "target branch: healthy"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing in:\n%s", want, out)
		}
	}
	for _, args := range [][]string{{"a-app-1", "--json"}, {"--json", "a-app-1"}} {
		out, err := page(t, dir, args...)
		var p Proof
		if err != nil || json.Unmarshal([]byte(out), &p) != nil || p.Verdict != FullyProven || !p.Log.Intact || p.Log.Records != 12 || len(p.Checklist) != 2 || !strings.Contains(out, `"gaps":[]`) {
			t.Errorf("%q: %v\n%s", args, err, out)
		}
	}
	for _, args := range [][]string{{}, {"a-app-1", "a-app-2"}, {"a-app-2"}, {"--days", "3"}} {
		if out, err := page(t, dir, args...); err == nil || out != "" {
			t.Errorf("%q has an answer: %s", args, out)
		}
	}
	if _, err := page(t, t.TempDir(), "a-app-1"); err == nil {
		t.Error("a folder without a log has an answer")
	}
}
