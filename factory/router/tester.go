package router

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/plan/ask"
	"github.com/itumor/proofmill/factory/ports"
)

//go:embed tester.md
var testerPrompt string

const (
	maxProbes   = 5
	maxSentence = 500
	// probeGrace is how many seconds the sandbox of a test lives longer than its command may take.
	probeGrace = 60
	// probeKilled is the exit code of a command that ran out of time or memory.
	probeKilled = 137
)

// testerGuide is all that the writer hears about the tests of the tester.
const testerGuide = `

## Tests from the ticket

Somebody who knows only the ticket wrote tests for it. They run on your finished change, and you do not
see them. So meet every sentence of the ticket, and not only the checks of the plan.
`

// probe is a test that the tester wrote from one sentence of the ticket. It stays in the data of the
// job: no repo, request, record or writer gets its file or its command.
type probe struct {
	Repo     string `json:"repo"`
	Sentence string `json:"sentence"`
	File     string `json:"file"`
	Content  string `json:"content"`
	Command  string `json:"command"`
}

// testsFor is what the tester wrote for some repos, so that another plan for them does not ask again.
type testsFor struct {
	Repos  []string `json:"repos"`
	Probes []probe  `json:"probes"`
}

// tester lets the model of the role tester write tests from the ticket, before the writer starts, and
// keeps those that do not pass yet. An empty state means that the job goes on.
func (j *job) tester(ctx context.Context) (string, error) {
	j.probes, j.tested = nil, true
	// The ticket of an update is made by the factory and holds the diff of the bot, which the tester must not see.
	if !j.cfg.Tester() || j.update != nil {
		return "", nil
	}
	writer, err := j.worker()
	if errors.Is(err, config.ErrProfile) {
		return "refused", fmt.Errorf("refused: %w", err)
	} else if err != nil {
		return "failed", err
	}
	w, err := j.models.Worker(config.TesterRole)
	if err != nil {
		return "failed", fmt.Errorf("the tester has no model: %w", err)
	}
	if w.Model == writer.Model {
		return "failed", fmt.Errorf("the tester uses the same model as the writer: %s", w.Model)
	}
	var repos []string
	for _, u := range j.units {
		repos = append(repos, u.repo)
	}
	slices.Sort(repos) // their order comes from the plan
	if j.wrote == nil || !slices.Equal(j.wrote.Repos, repos) {
		if err := j.ask(); err != nil {
			return "failed", err
		}
		var list []probe
		if err := j.attempt(ctx, "build", func() (err error) {
			var used contract.Usage
			list, used, err = j.askTester(ctx, w, repos)
			return j.spent(ctx, used, err)
		}); err != nil {
			return "failed", err
		}
		j.wrote = &testsFor{repos, list}
	}
	for _, p := range j.wrote.Probes {
		i := slices.IndexFunc(j.units, func(u *unit) bool { return u.repo == p.Repo })
		fits, exit, err := j.probe(ctx, j.units[i], writer.Image, "HEAD", p)
		if err != nil {
			return "failed", err
		}
		// One that ran out of time or memory does not show that the sentence is still open.
		if fits && exit != 0 && exit != probeKilled {
			j.probes = append(j.probes, p)
		}
	}
	if err := j.record("tester", j.ticket.Key, map[string]any{"model": w.Model, "written": len(j.wrote.Probes), "left_out": len(j.wrote.Probes) - len(j.probes)}); err != nil {
		return "failed", err
	}
	return "", nil
}

// askTester gives the ticket and the repos as they are now to the tester, and nothing else.
func (j *job) askTester(ctx context.Context, w ports.Worker, repos []string) (out []probe, used contract.Usage, err error) {
	dir, err := os.MkdirTemp(j.tmp, "tester-")
	if err != nil {
		return nil, used, err
	}
	defer os.RemoveAll(dir)
	var text strings.Builder
	text.WriteString(testerPrompt + "\n## Repositories\n\n")
	for _, repo := range repos {
		i := slices.IndexFunc(j.units, func(u *unit) bool { return u.repo == repo })
		if err := snapshot(ctx, j.units[i].clone, "HEAD", filepath.Join(dir, "repos", filepath.FromSlash(repo))); err != nil {
			return nil, used, err
		}
		fmt.Fprintf(&text, "- %q in `repos/%s`\n", repo, repo)
	}
	ticket := j.ticket
	ticket.Body = withoutPlan(ticket.Body)
	used, err = ask.Do(ctx, ask.Question{Sandbox: j.sandbox, Worker: w, Role: config.TesterRole, Ticket: ticket, Dir: dir,
		Prompt: text.String(), Answer: "tests.json", Limits: j.cfg.WorkerLimits(),
		Take: func(b []byte) error {
			var in struct {
				Tests []probe `json:"tests"`
			}
			if err := ask.JSON(b, &in); err != nil {
				return err
			}
			if in.Tests == nil {
				return errors.New("the list of tests is missing")
			}
			out = in.Tests
			return usable(out, repos, ticket)
		}})
	if err != nil {
		return nil, used, err
	}
	return out, used, nil
}

// usable says what is wrong with an answer of the tester. It names a test by its number, because the
// text can reach the audit log.
func usable(list []probe, repos []string, t contract.Ticket) error {
	if len(list) > maxProbes {
		return fmt.Errorf("there are %d tests, the limit is %d", len(list), maxProbes)
	}
	said := oneLine(t.Title) + "\n" + oneLine(t.Body)
	for i, p := range list {
		sentence := oneLine(p.Sentence)
		bad := ""
		switch {
		case !slices.Contains(repos, p.Repo):
			bad = "names a repository that is not in the list"
		case sentence == "" || len(sentence) > maxSentence:
			bad = fmt.Sprintf("needs a sentence of the ticket with up to %d characters", maxSentence)
		case !strings.Contains(said, sentence):
			bad = "has a sentence that does not stand in the ticket word for word"
		case !filepath.IsLocal(p.File) || filepath.Clean(p.File) == "." || strings.HasSuffix(p.File, "/") ||
			slices.ContainsFunc(strings.Split(p.File, "/"), func(s string) bool { return strings.EqualFold(s, ".git") }):
			bad = "needs a file inside the repository"
		case strings.TrimSpace(p.Content) == "":
			bad = "has an empty file"
		case strings.TrimSpace(p.Command) == "":
			bad = "has no command"
		}
		if bad != "" {
			return fmt.Errorf("test %d %s", i+1, bad)
		}
	}
	return nil
}

// planBlock starts a plan that a person wrote into the ticket, see package intake.
var planBlock = regexp.MustCompile(`^proofmill-plan:[ \t]*$`)

// withoutPlan takes such a plan out of the text of a ticket: its first line and all indented, empty and
// comment lines behind it. The intake refuses every other form.
func withoutPlan(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	start := slices.IndexFunc(lines, planBlock.MatchString)
	if start < 0 {
		return text
	}
	end := start + 1
	for end < len(lines) && (strings.TrimSpace(lines[end]) == "" || strings.ContainsRune(" \t#", rune(lines[end][0]))) {
		end++
	}
	return strings.Join(slices.Delete(lines, start, end), "\n")
}

// snapshot writes the files of a git tree to a new folder, without the history. The attributes come from
// an empty tree, so that no .gitattributes changes a file on the way.
func snapshot(ctx context.Context, clone, tree, to string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	env := []string{"GIT_INDEX_FILE=" + to + ".index"}
	defer os.Remove(to + ".index")
	if _, err := patch.Git(ctx, clone, env, nil, "read-tree", tree); err != nil {
		return err
	}
	none, err := patch.Git(ctx, clone, nil, nil, "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return err
	}
	_, err = patch.Git(ctx, clone, env, nil, "--attr-source="+strings.TrimSpace(string(none)), "checkout-index", "--all", "--prefix="+to+"/")
	return err
}

// probeWrap runs $1 for at most $3 seconds and shows nothing that it prints, because that can repeat the
// test. The word $2, which the test does not know, says whether the command came to its end.
const probeWrap = `t=
command -v timeout >/dev/null 2>&1 && t="timeout -s KILL $3"
echo "$2 begin"
$t sh -c "$1" >/dev/null 2>&1 </dev/null
rc=$?
echo "$2 end"
[ $rc = 125 ] && rc=1
exit $rc`

// probe runs one test in a fresh copy of a tree. fits is false when its file has no place there. One that
// was killed runs once more, because the machine may only have been busy.
func (j *job) probe(ctx context.Context, u *unit, image, tree string, p probe) (fits bool, exit int, err error) {
	for range 2 {
		if err = j.attempt(ctx, "checks", func() (err error) {
			fits, exit, err = j.probeOnce(ctx, u, image, tree, p)
			return err
		}); err != nil || !fits || exit != probeKilled {
			break
		}
	}
	return fits, exit, err
}

func (j *job) probeOnce(ctx context.Context, u *unit, image, tree string, p probe) (fits bool, exit int, err error) {
	dir, err := os.MkdirTemp(j.tmp, "probe-")
	if err != nil {
		return false, 0, err
	}
	defer os.RemoveAll(dir)
	source := filepath.Join(dir, "tree")
	if err := snapshot(ctx, u.clone, tree, source); err != nil {
		return false, 0, err
	}
	if fits, err := put(source, p); err != nil || !fits {
		return false, 0, err
	}
	seconds := 60 * int(j.cfg.Limit("check_minutes"))
	word := rand.Text()
	// The test gets no plan either: this one only has the form that a sandbox may ask for.
	task := contract.Plan{Scope: "Run one test", Changes: []contract.Change{{Repo: u.repo, Files: []string{p.File}}}, RiskClass: "docs",
		AcceptanceChecks: []contract.Check{{Name: "test", Command: p.Command}}, ExpectedResult: "exit code 0"}
	o, err := j.sandbox.Run(ctx, ports.Run{Image: image, Source: source, Plan: task, Ticket: contract.Ticket{Key: j.ticket.Key, Title: j.ticket.Title},
		Limits:  contract.Limits{CPU: j.cfg.Limit("check_cpus"), MemoryMB: int(j.cfg.Limit("check_memory_mb")), TimeoutS: seconds + probeGrace},
		Command: []string{"sh", "-c", probeWrap, "sh", p.Command, word, strconv.Itoa(seconds)}})
	if err != nil {
		return true, 0, err
	}
	// A provider may keep no log. Otherwise a sandbox that ended early says nothing about the ticket.
	if o.ExitCode != 0 && o.ExitCode != probeKilled && o.Log != "" && !strings.Contains(o.Log, word+" end") {
		return true, 0, fmt.Errorf("the sandbox ended with exit code %d before a test from the ticket did", o.ExitCode)
	}
	return true, o.ExitCode, nil
}

// put adds the file of a test to a tree. It never replaces a file and never leaves the tree, also when
// the repo has a symbolic link.
func put(tree string, p probe) (fits bool, err error) {
	root, err := os.OpenRoot(tree)
	if err != nil {
		return false, err
	}
	defer root.Close()
	name := filepath.Clean(p.File)
	if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return false, err
	}
	return true, root.WriteFile(name, []byte(p.Content), 0o644)
}

// examine runs the tests of the tester on the finished change of u and adds what they say to its
// evidence. A failed one does not refuse the change: the test can be wrong too, so a person decides.
func (j *job) examine(ctx context.Context, u *unit) (string, error) {
	if !slices.ContainsFunc(j.probes, func(p probe) bool { return p.Repo == u.repo }) {
		return "", nil
	}
	w, err := j.worker()
	if err != nil {
		return "failed", err
	}
	tree, err := patch.Git(ctx, u.clone, nil, nil, "write-tree")
	if err != nil {
		return "failed", err
	}
	var all []contract.Evidence
	for i, p := range j.probes {
		if p.Repo != u.repo {
			continue
		}
		fits, exit, err := j.probe(ctx, u, w.Image, strings.TrimSpace(string(tree)), p)
		if err != nil {
			return "failed", err
		}
		e := contract.Evidence{Name: fmt.Sprintf("ticket test %d", i+1), Result: "failed"}
		said := fmt.Sprintf("%q", oneLine(Visible(p.Sentence)))
		switch {
		case !fits:
			e.Result, e.Summary = "skipped", "the change has a file in the place of the test, so nobody knows whether this sentence of the ticket is fulfilled: "+said
		case exit == 0:
			e.Result, e.Summary = "passed", "the test for this sentence of the ticket passes: "+said
		case exit == probeKilled:
			e.Result, e.Summary = "skipped", "memory or time ran out twice, so nobody knows whether this sentence of the ticket is fulfilled: "+said
		case exit == 126 || exit == 127:
			e.Result, e.Summary = "skipped", "the test found a command missing, so nobody knows whether this sentence of the ticket is fulfilled: "+said
		default:
			e.Summary = "this sentence of the ticket is not fulfilled, or its test is wrong, so a person has to decide: " + said
		}
		all = append(all, e)
	}
	// Work of an earlier run comes with what they said about the change before.
	u.evidence = slices.DeleteFunc(u.evidence, func(old contract.Evidence) bool {
		return slices.ContainsFunc(all, func(e contract.Evidence) bool { return e.Name == old.Name })
	})
	first := len(u.evidence)
	for _, e := range all {
		u.add([]contract.Evidence{e}, u.secrets) // one by one, because it ends at the first that failed
	}
	if err := j.record("tester.result", j.ticket.Key, map[string]any{"repo": u.repo, "round": u.round, "patch_sha256": patch.Sum(u.patch), "evidence": u.evidence[first:]}); err != nil {
		return "failed", err
	}
	return "", nil
}

// told is the guide of the writer. It says that there are tests from the ticket, and not what they check.
func (j *job) told() string {
	if len(j.probes) == 0 {
		return j.guide
	}
	return j.guide + testerGuide
}
