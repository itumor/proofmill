package afterwards

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

// ErrNotMerged means that the request is not on the base branch, so there is nothing to revert.
var ErrNotMerged = errors.New("not merged")

// job is what the audit log knows about a job that reached a request.
type job struct {
	key      string
	route    int // index in Config.Routes
	class    string
	requests []request // in merge order
}

type request struct{ repo, id, url string }

var number = regexp.MustCompile(`^[0-9]+$`)

// requestsOf returns the addresses of the requests of a job. Also a job that ended as refused can
// have some, when the CI of the forge failed.
func requestsOf(recs []audit.Record, key string) (urls []string, err error) {
	for _, r := range recs {
		if r.Job != key || !strings.HasPrefix(r.Action, "job.") {
			continue
		}
		var d struct{ Result struct{ Requests []string } }
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			return nil, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		if len(d.Result.Requests) > 0 {
			urls = d.Result.Requests
		}
	}
	return urls, nil
}

// findJob reads the requests of a job from the audit log, which is the only record that outlives
// the run.
func findJob(c *config.Config, recs []audit.Record, key string) (job, error) {
	j := job{key: key, route: -1}
	var plan contract.Plan
	for _, r := range recs {
		if r.Job != key {
			continue
		}
		var d struct {
			Plan contract.Plan
		}
		if r.Action != "plan" {
			continue
		}
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			return j, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		plan = d.Plan
	}
	urls, err := requestsOf(recs, key)
	if err != nil {
		return j, err
	}
	if len(urls) == 0 {
		return j, audit.Missing(recs, key, "request")
	}
	j.class = plan.RiskClass
	var routes []int
	forges := map[string]bool{}
	for i, r := range c.Routes {
		all := len(plan.Changes) > 0
		for _, ch := range plan.Changes {
			all = all && slices.Contains(r.To.Repos, ch.Repo)
		}
		if !all {
			continue
		}
		if j.route < 0 && host(urls[0]) == home(c.Connections[r.To.Connection]) {
			j.route = i
		}
		routes, forges[r.To.Connection] = append(routes, i), true
	}
	if j.route < 0 && len(forges) == 1 { // the forge calls itself by another name than the config
		j.route = routes[0]
	}
	if j.route < 0 {
		return j, fmt.Errorf("no route of the config leads to the repos of job %s", key)
	}
	// Only a program of the company can write an address without the name of the repo.
	outside := !slices.Contains(c.Feature("request").Names(), "builtin")
	for _, u := range urls {
		q := request{url: u, repo: repoOf(u, plan.Changes, outside)}
		if q.repo == "" {
			return j, fmt.Errorf("cannot tell the repo of request %s", u)
		}
		if id := path.Base(u); number.MatchString(id) { // GitHub, GitLab and Gitea end the address in the number
			q.id = id
		}
		j.requests = append(j.requests, q)
	}
	return j, nil
}

// host is the server of an address, written in one way.
func host(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// home is the server of a connection. GitHub and GitLab have a public one, which needs no url.
func home(c config.Connection) string {
	return host(cmp.Or(c.URL, map[string]string{"github": "https://github.com", "gitlab": "https://gitlab.com"}[c.Type]))
}

// repoOf finds the repo in the address of a request. Forges ignore capital letters. acme/app is a
// part of x/acme/app, so the longest name wins.
func repoOf(address string, changes []contract.Change, outside bool) string {
	best := ""
	for _, ch := range changes {
		if strings.Contains(strings.ToLower(address), "/"+strings.ToLower(ch.Repo)+"/") && len(ch.Repo) > len(best) {
			best = ch.Repo
		}
	}
	if best == "" && outside && len(changes) == 1 {
		return changes[0].Repo
	}
	return best
}

// merged is a request that is on the base branch, in a full clone of its repo.
type merged struct {
	request
	base, dir    string
	remote       string
	env, secrets []string
	commits      []string // on the base branch, newest first
	mainline     bool     // the one commit is a merge commit
	title        string
	at           time.Time // when it was merged
}

func git(ctx context.Context, dir string, env []string, stdin []byte, args ...string) (string, error) {
	b, err := patch.Git(ctx, dir, env, stdin, args...)
	return strings.TrimSpace(string(b)), err
}

// Landed is an optional method of a forge. An external one does not have it, and then git alone is
// asked, which cannot see every squash and knows no time of the merge.
type Landed interface {
	Landed(ctx context.Context, repo, id string) (ports.Landing, error)
}

// locate clones the repo and finds the commits that brought the request in.
func locate(ctx context.Context, f ports.Forge, key string, q request, tmp string) (merged, error) {
	m := merged{request: q}
	var err error
	if m.base, err = f.Base(ctx, q.repo); err != nil {
		return m, err
	}
	m.remote, m.env, m.secrets = f.Remote(q.repo)
	if m.dir, err = os.MkdirTemp(tmp, "repo-"); err != nil {
		return m, err
	}
	if _, err := git(ctx, tmp, m.env, nil, "clone", "--quiet", "--no-tags", "--branch", m.base, "--", m.remote, m.dir); err != nil {
		return m, err
	}
	const head = "refs/" + proofmill.Name + "/head"
	found := false
	refs := []string{"refs/heads/" + proofmill.Name + "/" + key}
	if q.id != "" {
		refs = append([]string{"refs/pull/" + q.id + "/head", "refs/merge-requests/" + q.id + "/head"}, refs...)
	}
	for _, ref := range refs {
		if _, err := git(ctx, m.dir, m.env, nil, "fetch", "--quiet", "--no-tags", m.remote, "+"+ref+":"+head); err == nil {
			found = true
			break
		}
	}
	var l ports.Landing
	if x, ok := f.(Landed); ok && q.id != "" {
		if l, err = x.Landed(ctx, q.repo, q.id); err != nil {
			return m, err
		}
	}
	here := false // the base branch may have been rewritten since
	if l.State == "merged" && sha.MatchString(l.Commit) {
		_, err := git(ctx, m.dir, nil, nil, "merge-base", "--is-ancestor", l.Commit, "HEAD")
		here = err == nil
	}
	subject := head
	switch {
	case here:
		m.at = l.At
		if !found { // GitLab forgets the head of a request some time after its merge
			subject = l.Commit
		}
		m.commits, m.mainline, err = brought(ctx, m.dir, l, found, head, key)
	case !found:
		return m, fmt.Errorf("%s: the head of request %s cannot be fetched", q.repo, q.id)
	default: // also a request that a person merged with git, so that the forge calls it open or closed
		m.commits, m.mainline, err = landed(ctx, m.dir, head, key)
	}
	if err != nil {
		return m, fmt.Errorf("%s request %s: %w", q.repo, q.id, err)
	}
	if m.at.IsZero() {
		at, err := git(ctx, m.dir, nil, nil, "log", "-1", "--format=%cI", m.commits[0])
		if err != nil {
			return m, err
		}
		if m.at, err = time.Parse(time.RFC3339, at); err != nil {
			return m, err
		}
	}
	m.title, err = git(ctx, m.dir, nil, nil, "log", "-1", "--format=%s", subject)
	return m, err
}

var sha = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func parents(ctx context.Context, dir, commit string) (int, error) {
	line, err := git(ctx, dir, nil, nil, "rev-list", "--parents", "-n", "1", commit)
	return len(strings.Fields(line)) - 1, err
}

// brought returns the commits that the forge put on the base branch, newest first. The forge names
// the newest one. A merge commit and a squash are one commit. A rebase and a fast-forward are as many as
// the request has, and they keep subject and author date.
func brought(ctx context.Context, dir string, l ports.Landing, found bool, head, key string) ([]string, bool, error) {
	n, err := parents(ctx, dir, l.Commit)
	if err != nil || n > 1 || !found {
		return []string{l.Commit}, n > 1, err
	}
	from := l.Base
	if _, err := git(ctx, dir, nil, nil, "merge-base", "--is-ancestor", from, head); from == "" || err != nil {
		if from, err = git(ctx, dir, nil, nil, "merge-base", "HEAD", head); err != nil {
			return nil, false, err
		}
	}
	tip, err := git(ctx, dir, nil, nil, "rev-parse", head)
	if err != nil {
		return nil, false, err
	}
	if from == tip { // a fast-forward, and the forge does not say where the request began
		return landed(ctx, dir, head, key)
	}
	list := func(end string) ([]string, error) {
		out, err := git(ctx, dir, nil, nil, "log", "--first-parent", "--format=%H %at %s", from+".."+end)
		return strings.Split(out, "\n"), err
	}
	of, err := list(head)
	if err != nil {
		return nil, false, err
	}
	on, err := list(l.Commit)
	if err != nil {
		return nil, false, err
	}
	mine := map[string]bool{}
	for _, c := range of {
		_, what, _ := strings.Cut(c, " ")
		mine[what] = true
	}
	var out []string
	for _, c := range on {
		id, what, _ := strings.Cut(c, " ")
		if !mine[what] {
			break
		}
		if n, err := parents(ctx, dir, id); err != nil {
			return nil, false, err
		} else if n > 1 {
			return nil, false, errors.New("the request holds a merge commit of its own, so a person has to write this revert")
		}
		out = append(out, id)
	}
	if len(out) == 0 { // a squash
		out = []string{l.Commit}
	}
	return out, false, nil
}

// landed finds the commits of HEAD's first-parent line that contain the request with git alone.
func landed(ctx context.Context, dir, head, key string) ([]string, bool, error) {
	line, err := git(ctx, dir, nil, nil, "rev-list", "--first-parent", "--parents", "HEAD")
	if err != nil {
		return nil, false, err
	}
	tip, err := git(ctx, dir, nil, nil, "rev-parse", head)
	if err != nil {
		return nil, false, err
	}
	forward := false
	for _, l := range strings.Split(line, "\n") {
		c := strings.Fields(l)
		if len(c) > 2 && slices.Contains(c[2:], tip) {
			return c[:1], true, nil
		}
		forward = forward || c[0] == tip
	}
	if forward { // fast-forward: go back to the factory's own commit, a person may have added more
		log, err := git(ctx, dir, nil, nil, "log", "--first-parent", "-n", "50", "--format=%H %s", head)
		if err != nil {
			return nil, false, err
		}
		var all []string
		first := 0 // a repair has the same subject as the first commit, so the oldest one counts
		for _, l := range strings.Split(log, "\n") {
			id, subject, _ := strings.Cut(l, " ")
			all = append(all, id)
			if strings.HasPrefix(subject, key+": ") {
				first = len(all)
			}
		}
		if first > 0 {
			return all[:first], false, nil
		}
		return nil, false, errors.New("merged by fast-forward, and its first commit cannot be told, so a person has to look")
	}

	// Squash or rebase made new commits. Their patch id is the same.
	from, err := git(ctx, dir, nil, nil, "merge-base", "HEAD", head)
	if err != nil {
		return nil, false, err
	}
	onBase, err := patchIDs(ctx, dir, "log", "-p", "--first-parent", "--format=commit %H", from+"..HEAD")
	if err != nil {
		return nil, false, err
	}
	whole, err := patchIDs(ctx, dir, "diff", from, head)
	if err != nil {
		return nil, false, err
	}
	single, err := patchIDs(ctx, dir, "log", "-p", "--no-merges", "--format=commit %H", from+".."+head)
	if err != nil {
		return nil, false, err
	}
	for _, want := range [][][2]string{whole, single} {
		var out []string
		for _, w := range want {
			for _, b := range onBase {
				if b[0] == w[0] {
					out = append(out, b[1])
					break
				}
			}
		}
		if len(want) > 0 && len(out) == len(want) {
			n, err := parents(ctx, dir, out[0]) // a squash can come with a merge commit
			return out, len(out) == 1 && n > 1, err
		}
	}
	return nil, false, ErrNotMerged
}

// patchIDs returns pairs of patch id and commit, newest first.
func patchIDs(ctx context.Context, dir string, args ...string) ([][2]string, error) {
	args = append([]string{args[0], "--no-ext-diff", "--no-textconv", "--no-renames"}, args[1:]...)
	text, err := patch.Git(ctx, dir, nil, nil, args...)
	if err != nil || len(text) == 0 {
		return nil, err
	}
	ids, err := git(ctx, dir, nil, text, "patch-id", "--stable")
	var out [][2]string
	for _, l := range strings.Split(ids, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			out = append(out, [2]string{f[0], f[1]})
		}
	}
	return out, err
}

func (m merged) branch(key string) string {
	return proofmill.Name + "/revert-" + key + "-" + m.commits[0][:12]
}

// draft is a revert that is committed in the clone and not pushed yet.
type draft struct {
	merged
	files []string
	patch []byte
	again bool // the branch is on the forge from an earlier try that stopped before the request
}

// ErrNothing means that the change is on the base branch no more.
var ErrNothing = errors.New("nothing left to revert")

// prepare builds the revert and holds it to the same rules as a worker's patch. A revert can bring
// back a secret that the merged change removed, for example.
func prepare(ctx context.Context, m merged, key string) (draft, error) {
	d := draft{merged: m}
	args := []string{"revert", "--no-commit"}
	if m.mainline {
		args = append(args, "-m", "1")
	}
	id := Identity()
	if _, err := git(ctx, m.dir, id, nil, append(args, m.commits...)...); err != nil {
		return d, fmt.Errorf("%s: later changes touch the same lines, so a person has to write this revert: %w", m.repo, err)
	}
	p, err := patch.Git(ctx, m.dir, nil, nil, "diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD")
	if err != nil {
		return d, err
	}
	names, err := patch.Git(ctx, m.dir, nil, nil, "diff", "--cached", "--name-only", "-z", "--no-renames", "HEAD")
	if err != nil {
		return d, err
	}
	if len(p) == 0 {
		return d, fmt.Errorf("%s: %w", m.repo, ErrNothing)
	}
	for _, reset := range [][]string{{"revert", "--quit"}, {"reset", "--quiet", "--hard", "HEAD"}, {"clean", "--quiet", "-ffdx"}} {
		if _, err := git(ctx, m.dir, nil, nil, reset...); err != nil {
			return d, err
		}
	}
	scope := strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00")
	if d.files, err = patch.Apply(ctx, m.dir, p, scope, m.secrets); err != nil {
		return d, fmt.Errorf("%s: %w", m.repo, err)
	}
	d.patch = p
	msg := "Revert \"" + router.Inert(oneLine(m.title)) + "\"\n\nReverts " + strings.Join(m.commits, ", ") + "\n"
	if _, err := git(ctx, m.dir, id, []byte(msg), "commit", "--quiet", "--no-verify", "-F", "-"); err != nil {
		return d, err
	}
	d.again, err = Pushed(ctx, m.dir, m.env, m.remote, m.branch(key))
	if err != nil {
		return d, fmt.Errorf("%s: %w", m.repo, err)
	}
	return d, nil
}

// Pushed says whether the branch is on the forge with the change of HEAD. A crash between push and
// request leaves it there, and then it is taken up again. The clone needs its history. Other content is not ours to touch.
func Pushed(ctx context.Context, dir string, env []string, remote, branch string) (bool, error) {
	const old = "refs/" + proofmill.Name + "/old"
	have, err := git(ctx, dir, env, nil, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil || have == "" {
		return false, err
	}
	if _, err := git(ctx, dir, env, nil, "fetch", "--quiet", "--no-tags", remote, "+refs/heads/"+branch+":"+old); err != nil {
		return false, err
	}
	a, err := patchIDs(ctx, dir, "diff", "HEAD~1", "HEAD")
	if err != nil {
		return false, err
	}
	b, err := patchIDs(ctx, dir, "diff", old+"~1", old)
	if err != nil {
		return false, err
	}
	// One commit on top of the base, and nothing of somebody else below it.
	_, err = git(ctx, dir, nil, nil, "merge-base", "--is-ancestor", old+"~1", "HEAD~1")
	if err != nil || len(a) != 1 || len(b) != 1 || a[0][0] != b[0][0] {
		return false, fmt.Errorf("branch %s exists with other content, so a person has to look", branch)
	}
	return true, nil
}

// Identity is the author of the factory's commits.
func Identity() []string {
	return []string{"GIT_AUTHOR_NAME=" + proofmill.Name, "GIT_AUTHOR_EMAIL=proofmill@localhost",
		"GIT_COMMITTER_NAME=" + proofmill.Name, "GIT_COMMITTER_EMAIL=proofmill@localhost"}
}

// Reverted is one revert request.
type Reverted struct {
	Repo    string   `json:"repo"`
	URL     string   `json:"url,omitempty"`
	Reverts string   `json:"reverts"`
	Commits []string `json:"commits,omitempty"`
	Skipped string   `json:"skipped,omitempty"` // why there is no request
	Existed bool     `json:"existed,omitempty"`
}

// push is the revert as the gate wants it. HEAD is the revert, and below it is the base branch from the forge.
func (d draft) push(key string) outgoing.Push {
	return outgoing.Push{Dir: d.dir, Env: d.env, URL: d.remote, Commit: "HEAD", Branch: d.branch(key), Base: "HEAD~1"}
}

// revert opens one draft request for each merged request of the job, last merged first. Nothing is
// pushed before every revert is ready. It never forces a push and never merges. The gate comes with ctx.
func revert(ctx context.Context, f ports.Forge, j job, why string) ([]Reverted, error) {
	tmp, remove, err := scratch.Dir("proofmill-revert-")
	if err != nil {
		return nil, err
	}
	defer remove()
	var out []Reverted
	var ready []draft
	var at []int // position in out
	for _, q := range slices.Backward(j.requests) {
		m, err := locate(ctx, f, j.key, q, tmp)
		if err == nil {
			// A request that exists already is found before the revert is built, because a merged
			// revert leaves nothing to build.
			var old ports.Request
			if old, err = f.Find(ctx, q.repo, m.base, m.branch(j.key)); err == nil {
				r := Reverted{Repo: q.repo, URL: old.URL, Reverts: q.url, Commits: m.commits, Existed: true}
				if x, ok := f.(Landed); ok {
					l, err := x.Landed(ctx, q.repo, old.ID)
					if err != nil {
						return nil, err
					}
					switch l.State {
					case "closed":
						r.URL, r.Skipped = "", "a person closed the revert "+old.URL+", so open that one again if you want it"
					case "merged":
						r.URL, r.Skipped = "", "taken back already by "+old.URL
					}
				}
				out = append(out, r)
				continue
			} else if !errors.Is(err, ports.ErrNotFound) {
				return nil, err
			}
			var d draft
			if d, err = prepare(ctx, m, j.key); err == nil {
				ready, at = append(ready, d), append(at, len(out))
				out = append(out, Reverted{Repo: q.repo, Reverts: q.url, Commits: m.commits})
				continue
			}
		}
		if !errors.Is(err, ErrNotMerged) && !errors.Is(err, ErrNothing) {
			return nil, err
		}
		out = append(out, Reverted{Repo: q.repo, Reverts: q.url, Skipped: err.Error()})
	}
	// The subject can come from a person who added a commit, and it must not close an issue.
	title := func(d draft) string { return "Revert " + router.Inert(oneLine(d.title)) }
	gate := outgoing.From(ctx)
	texts := func(d draft, first []string) error {
		if err := gate.Texts(ctx, outgoing.Target{Dir: d.dir, Commit: "HEAD~1"}, outgoing.Text{What: "the title of the revert", Text: title(d)},
			outgoing.Text{What: revertText, Text: revertBody(j, d, why, first)}); err != nil {
			return fmt.Errorf("%s: %w", d.repo, err)
		}
		return nil
	}
	for _, d := range ready { // all of them, before the first push
		if kind := patch.FindSecret([]byte(title(d)+"\n"+revertBody(j, d, why, nil)), d.secrets); kind != "" {
			return nil, fmt.Errorf("refused: the text of the revert in %s contains a %s", d.repo, kind)
		}
		if err := texts(d, nil); err != nil {
			return nil, err
		}
		if len(ready) > 1 && !d.again {
			if _, err := gate.Check(ctx, d.push(j.key)); err != nil {
				return nil, fmt.Errorf("%s: %w", d.repo, err)
			}
		}
	}
	for i, d := range ready {
		var first []string
		for _, r := range out[:at[i]] {
			if r.URL != "" {
				first = append(first, r.URL)
			}
		}
		if !d.again {
			if err := gate.Push(ctx, d.push(j.key)); err != nil {
				return out, fmt.Errorf("%s: %w", d.repo, err)
			}
		}
		if len(first) > 0 { // the text has got the addresses of the others
			if err := texts(d, first); err != nil {
				return out, err
			}
		}
		req, err := f.Open(ctx, ports.OpenIn{Repo: d.repo, Base: d.base, Branch: d.branch(j.key), Title: title(d), Body: revertBody(j, d, why, first), DependsOn: first,
			Draft: true, PatchSHA256: patch.Sum(d.patch)})
		if err != nil {
			return out, err
		}
		out[at[i]].URL = req.URL
	}
	return out, nil
}

func infrastructure(files []string) bool {
	return slices.ContainsFunc(files, func(f string) bool {
		return slices.Contains([]string{".tf", ".tfvars", ".hcl", ".tofu"}, filepath.Ext(strings.TrimSuffix(f, ".json")))
	})
}

const revertText = "the text of the revert"

func revertBody(j job, d draft, why string, first []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Drafted by %s. A person decides whether to merge it.\n\n", proofmill.Name)
	b.WriteString(Fence(fmt.Sprintf("Job:      %s\nReverts:  %s\nCommits:  %s\nFiles:    %s\nReason:   %s\nTimeline: %s timeline %s (only when a check saw it broken)",
		j.key, d.url, strings.Join(d.commits, ", "), strings.Join(d.files, ", "), why, proofmill.Name, j.key)))
	if infrastructure(d.files) {
		b.WriteString("\n**Infrastructure: this revert is not enough.** A revert of the code does not undo what was applied. " +
			"Before a merge, make a new plan from this branch, and let a person read and approve that plan.\n")
	}
	fmt.Fprintf(&b, "\nPatch SHA-256: `%s`\n", patch.Sum(d.patch))
	if len(first) > 0 { // the forge reads the merge order from the last line
		b.WriteString("\nMerge first: " + strings.Join(first, ", ") + "\n")
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Fence shows untrusted text literally: no mention, link or image in it becomes active.
func Fence(s string) string { return router.Fence(s) }
