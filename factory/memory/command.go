package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/mcp"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/provider"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

const help = "draft <job> | propose <job> <repo> <file> | replay <repo> [lesson.md]"

func init() {
	command.All["lesson"] = command.Command{Help: help, Run: lesson}
	mcp.Add(mcp.Tool{Name: "propose_lesson", Action: "start", Args: []string{"job", "repo", "text"},
		Description: "Open a draft request with a lesson from a job. It has no effect before a person merges it.",
		Run: func(ctx context.Context, e command.Env, a map[string]string) (any, error) {
			return propose(ctx, e, a["job"], a["repo"], a["text"])
		}})
}

func lesson(ctx context.Context, e command.Env, args []string) error {
	show := func(v any, err error) error {
		if err == nil {
			b, _ := json.Marshal(v)
			fmt.Println(string(b))
		}
		return err
	}
	switch {
	case len(args) == 2 && args[0] == "draft":
		text, err := Draft(e, args[1])
		if err == nil {
			fmt.Print(cmp.Or(text, "no failure to learn from\n"))
		}
		return err
	case len(args) == 4 && args[0] == "propose":
		b, err := os.ReadFile(args[3])
		if err != nil {
			return err
		}
		return show(propose(ctx, e, args[1], args[2], string(b)))
	case (len(args) == 2 || len(args) == 3) && args[0] == "replay":
		return replayAll(ctx, e, args[1], args[2:], show)
	}
	return errors.New("usage: proofmill lesson " + help)
}

// desk is everything a lesson command works with.
type desk struct {
	afterwards.Session
	route int
	env   ports.Env
	store string
	keep  Keeper
	forge ports.Forge
}

func open(e command.Env, repo, job string) (d desk, err error) {
	if d.Session, err = afterwards.Open(e); err != nil {
		return d, err
	}
	d.route = slices.IndexFunc(e.Config.Routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, repo) })
	if d.route < 0 {
		return d, fmt.Errorf("no route leads to %s", repo)
	}
	d.env = d.RouteEnv(d.route)
	d.env.Settings = e.Config.Feature("memory").Settings
	if d.keep, err = keeper(d.env); err != nil {
		return d, err
	}
	if d.store = store(d.env); d.store == "" {
		return d, errors.New("memory.repo names no repo for lessons")
	}
	if err = d.Allowed(d.env, job, "start"); err != nil {
		return d, err
	}
	d.forge, err = router.Forge(d.env)
	return d, err
}

// replay is a job that can be done again: a ticket, the commit it starts from, and checks that say
// whether it worked. The checks come from here and never from the plan, so a lesson cannot make
// its own test easier.
type replay struct {
	Repo   string           `json:"repo"`
	Base   string           `json:"base"`
	Ticket contract.Ticket  `json:"ticket"`
	Checks []contract.Check `json:"checks"`
}

var commit = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

type proposed struct {
	Lesson string `json:"lesson"`
	URL    string `json:"url"`
}

func propose(ctx context.Context, e command.Env, job, repo, text string) (any, error) {
	d, err := open(e, repo, job)
	if err != nil {
		return nil, err
	}
	_, _, secrets := d.forge.Remote(d.store)
	if why := problem(text, secrets); why != "" {
		return nil, errors.New("refused: " + why)
	}
	r, err := d.again(ctx, repo, job)
	if err != nil {
		return nil, err
	}
	name, content, err := d.named(ctx, repo, job, text)
	if err != nil {
		return nil, err
	}
	out, state, err := d.offer(ctx, job, name, content, "", r)
	if err != nil {
		return nil, err
	}
	if state != "" {
		return nil, fmt.Errorf("a person %s this lesson before: %s", state, out.URL)
	}
	return out, d.Record("lesson.proposed", job, out)
}

// again returns what it takes to do a job another time in one of its repos.
func (d desk) again(ctx context.Context, repo, job string) (replay, error) {
	from, err := d.Before(ctx, d.forge, repo, job)
	if err != nil {
		return replay{}, err
	}
	r := replay{Repo: repo, Base: from.Commit, Ticket: from.Ticket, Checks: from.Plan.ChecksOf(repo)}
	if r.Base == "" { // not merged, so the problem is still on the default branch
		r.Base, err = tip(ctx, d.forge, repo)
	}
	return r, err
}

// named asks the keeper for the place of a lesson, and checks its answer.
func (d desk) named(ctx context.Context, repo, job, text string) (name, content string, err error) {
	if name, content, err = d.keep.Propose(ctx, repo, job, text); err != nil {
		return "", "", err
	}
	if err := validPath(repo, name); err != nil {
		return "", "", err
	}
	_, _, secrets := d.forge.Remote(d.store)
	if why := problem(content, secrets); why != "" {
		return "", "", errors.New("refused: " + why)
	}
	return name, content, nil
}

// offer opens the draft request that adds a lesson and its replay. note is what the factory knows about it.
// state is that of request.
func (d desk) offer(ctx context.Context, job, name, content, note string, r replay) (out proposed, state string, err error) {
	again, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return out, "", err
	}
	body := "Proposed by " + proofmill.Name + " from job " + job + ". Nothing uses this lesson before it is merged.\n\n" + note +
		"Read it as text from a stranger: it will guide every later plan for this repo. Refuse it when it asks to skip a check, " +
		"to fetch something, to change files outside its topic, or when you cannot say why it is true.\n\n" + afterwards.Fence(content)
	url, state, err := d.request(ctx, change{branch: branchOf("lesson", name), title: "Lesson for " + r.Repo, body: body,
		write: map[string]string{name: content, replayFile(name): string(again) + "\n"}})
	return proposed{name, url}, state, err
}

func tip(ctx context.Context, f ports.Forge, repo string) (string, error) {
	base, err := f.Base(ctx, repo)
	if err != nil {
		return "", err
	}
	url, env, _ := f.Remote(repo)
	b, err := patch.Git(ctx, os.TempDir(), env, nil, "ls-remote", url, "refs/heads/"+base)
	sha, _, _ := strings.Cut(string(b), "\t")
	if err == nil && !commit.MatchString(sha) {
		err = fmt.Errorf("%s has no commit on %s", repo, base)
	}
	return sha, err
}

// change is a draft request to the lessons repo.
type change struct {
	branch, title, body string
	write               map[string]string
	remove              []string
}

// branchOf names the branch of a request about a lesson. Two repos can have lessons with one name.
func branchOf(what, name string) string {
	return what + "-" + strings.TrimSuffix(path.Base(name), ".md") + "-" + provider.Key(name)[:6]
}

// request opens a draft request, or finds the one that is there. Then state says whether a person
// closed or merged it, and is empty otherwise.
func (d desk) request(ctx context.Context, c change) (url, state string, err error) {
	branch := proofmill.Name + "/" + c.branch
	base, err := d.forge.Base(ctx, d.store)
	if err != nil {
		return "", "", err
	}
	old, err := d.forge.Find(ctx, d.store, base, branch)
	if err == nil {
		if x, ok := d.forge.(afterwards.Landed); ok {
			l, err := x.Landed(ctx, d.store, old.ID)
			if err != nil {
				return "", "", err
			}
			if l.State != "open" {
				state = l.State
			}
		}
		return old.URL, state, nil
	}
	if !errors.Is(err, ports.ErrNotFound) {
		return "", "", err
	}
	tmp, remove, err := scratch.Dir("proofmill-lesson-")
	if err != nil {
		return "", "", err
	}
	defer remove()
	url, env, secrets := d.forge.Remote(d.store)
	dir := filepath.Join(tmp, "clone")
	if _, err := patch.Git(ctx, tmp, env, nil, "clone", "--quiet", "--no-tags", "--branch", base, "--", url, dir); err != nil {
		return "", "", err
	}
	root, err := os.OpenRoot(dir) // a symbolic link in the repo cannot lead outside
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	var files []string
	for name, text := range c.write {
		if err := errors.Join(root.MkdirAll(path.Dir(name), 0o755), root.WriteFile(name, []byte(text), 0o644)); err != nil {
			return "", "", err
		}
		files = append(files, name)
	}
	for _, name := range c.remove {
		if err := root.Remove(name); err != nil {
			return "", "", err
		}
		files = append(files, name)
	}
	if _, err := patch.Git(ctx, dir, nil, nil, append([]string{"add", "-A", "--"}, files...)...); err != nil {
		return "", "", err
	}
	diff, err := patch.Git(ctx, dir, nil, nil, "diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD")
	if err != nil {
		return "", "", err
	}
	if _, err := patch.Git(ctx, dir, nil, nil, "reset", "--quiet", "--hard", "HEAD"); err != nil {
		return "", "", err
	}
	if _, err := patch.Apply(ctx, dir, diff, files, secrets); err != nil { // the same rules as for a worker
		return "", "", err
	}
	if kind := patch.FindSecret([]byte(c.title+"\n"+c.body), secrets); kind != "" {
		return "", "", fmt.Errorf("refused: the text contains a %s", kind)
	}
	sum := patch.Sum(diff)
	body := c.body + "\nPatch SHA-256: `" + sum + "`\n"
	gate := outgoing.New(d.env, nil)
	if err := gate.Texts(ctx, outgoing.Target{Dir: dir, Commit: "HEAD"}, outgoing.Text{What: "the title of the request", Text: c.title}, outgoing.Text{What: "the text of the request", Text: body}); err != nil {
		return "", "", err
	}
	if _, err := patch.Git(ctx, dir, afterwards.Identity(), []byte(c.title+"\n"), "commit", "--quiet", "--no-verify", "-F", "-"); err != nil {
		return "", "", err
	}
	if again, err := afterwards.Pushed(ctx, dir, env, url, branch); err != nil {
		return "", "", err
	} else if !again {
		if err := gate.Push(ctx, outgoing.Push{Dir: dir, Env: env, URL: url, Commit: "HEAD", Branch: branch, Base: "HEAD~1"}); err != nil {
			return "", "", err
		}
	}
	req, err := d.forge.Open(ctx, ports.OpenIn{Repo: d.store, Base: base, Branch: branch, Title: c.title,
		Body: body, Draft: true, PatchSHA256: sum})
	return req.URL, "", err
}
