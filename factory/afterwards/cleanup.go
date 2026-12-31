package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

// Leftover is a branch that the factory pushed, that is still on the forge, and whose request was closed
// without a merge.
type Leftover struct {
	Job    string
	Repo   string
	Branch string
	URL    string // the newest request of the branch in the audit log
	Kept   string // why the branch has to stay; empty for a candidate
}

// pushed is a branch that the audit log knows, with every request that the log knows for it.
type pushed struct {
	Leftover
	route    int
	requests []request
	merged   bool // the log knows that one of them is merged, which is final
}

// Cleanup lists the branches that are left of closed requests. It only reads, and it writes no audit
// record. What could not be looked at is in the error, beside the list of the rest.
func Cleanup(ctx context.Context, e command.Env) ([]Leftover, error) {
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil {
		return nil, err
	}
	return leftovers(ctx, e.Config, recs, func(route int) (ports.Forge, error) {
		return router.Forge(ports.Env{Config: e.Config, Route: e.Config.Routes[route], Data: filepath.Join(e.Data, e.Config.Folder(route)),
			Record: func(string, string, any) error { return errors.New("cleanup writes no audit record") }})
	})
}

func leftovers(ctx context.Context, c *config.Config, recs []audit.Record, open func(route int) (ports.Forge, error)) ([]Leftover, error) {
	all, errs := pushedBranches(c, recs)
	type place struct{ connection, repo string }
	var places []place
	of := map[place][]*pushed{}
	for _, b := range all {
		if b.merged {
			continue
		}
		p := place{c.Routes[b.route].To.Connection, b.Repo}
		if of[p] == nil {
			places = append(places, p)
		}
		of[p] = append(of[p], b)
	}
	var out []Leftover
	for _, p := range places {
		if err := ctx.Err(); err != nil {
			return out, errors.Join(append(errs, err)...)
		}
		f, err := open(of[p][0].route)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.repo, err))
			continue
		}
		left, err := leftIn(ctx, f, p.repo, of[p])
		out = append(out, left...)
		if err != nil {
			_, _, secrets := f.Remote(p.repo)
			errs = append(errs, fmt.Errorf("%s: %s", p.repo, short(err, secrets)))
		}
	}
	return out, errors.Join(errs...)
}

// pushedBranches reads from the log which branches the factory pushed for a request. Nothing else names a branch.
func pushedBranches(c *config.Config, recs []audit.Record) (out []*pushed, errs []error) {
	_, known := gather(recs)
	seen := map[string]bool{} // by job and address: a job has many records with the same request
	add := func(route int, key, branch string, q request) {
		connection := c.Routes[route].To.Connection
		i := slices.IndexFunc(out, func(b *pushed) bool {
			return b.Repo == q.repo && b.Branch == branch && c.Routes[b.route].To.Connection == connection
		})
		if i < 0 {
			i = len(out)
			out = append(out, &pushed{Leftover: Leftover{Job: key, Repo: q.repo, Branch: branch}, route: route})
		}
		b := out[i]
		b.URL, b.requests = q.url, append(b.requests, q)
		b.merged = b.merged || known[key].state[q.url].State == "merged"
	}
	for i, r := range recs {
		job, revert := strings.HasPrefix(r.Action, "job."), r.Action == "revert"
		if !job && !revert {
			continue
		}
		var d struct {
			Result  struct{ Requests []string }
			Reverts []Reverted
		}
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			errs = append(errs, fmt.Errorf("audit record %d: %w", r.Seq, err))
			continue
		}
		fresh := map[string]bool{}
		note := func(url string) {
			if name := r.Job + " " + url; url != "" && !seen[name] {
				seen[name], fresh[url] = true, true
			}
		}
		if job {
			d.Reverts = nil
			for _, u := range d.Result.Requests {
				note(u)
			}
		}
		for _, x := range d.Reverts {
			note(x.URL)
		}
		if len(fresh) == 0 {
			continue
		}
		j, err := findJob(c, recs[:i+1], r.Job) // with the plan of that time
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Job, err))
			continue
		}
		if job {
			for _, q := range j.requests {
				if fresh[q.url] {
					add(j.route, r.Job, proofmill.Name+"/"+r.Job, q)
				}
			}
		}
		for _, x := range d.Reverts {
			if !fresh[x.URL] {
				continue
			}
			if len(x.Commits) == 0 || !sha.MatchString(x.Commits[0]) {
				errs = append(errs, fmt.Errorf("%s: the log does not name the branch of %s", r.Job, x.URL))
				continue
			}
			q := request{repo: x.Repo, url: x.URL}
			if id := path.Base(x.URL); number.MatchString(id) {
				q.id = id
			}
			add(j.route, r.Job, merged{commits: x.Commits}.branch(r.Job), q)
		}
	}
	return out, errs
}

// leftIn looks at the branches of one repo. A branch whose requests cannot be read is in the error only.
func leftIn(ctx context.Context, f ports.Forge, repo string, branches []*pushed) ([]Leftover, error) {
	remote, env, secrets := f.Remote(repo)
	refs, err := git(ctx, os.TempDir(), env, nil, "ls-remote", "--", remote,
		"refs/heads/"+proofmill.Name+"/*", "refs/pull/*/head", "refs/merge-requests/*/head")
	if err != nil {
		return nil, err
	}
	heads, others := map[string]string{}, map[string][]string{} // commit by branch, requests by commit
	for _, l := range strings.Split(refs, "\n") {
		commit, ref, _ := strings.Cut(l, "\t")
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			heads[name] = commit
		} else if id := path.Base(path.Dir(ref)); number.MatchString(id) {
			others[commit] = append(others[commit], id)
		}
	}
	branches = slices.DeleteFunc(slices.Clone(branches), func(b *pushed) bool { return heads[b.Branch] == "" })
	if len(branches) == 0 {
		return nil, nil
	}
	base, err := f.Base(ctx, repo)
	if err != nil {
		return nil, err
	}
	var errs []error
	var left []*pushed
	for _, b := range branches {
		closed, err := b.abandoned(ctx, f, base, others[heads[b.Branch]])
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.Branch, err))
		} else if closed {
			left = append(left, b)
		}
	}
	if len(left) == 0 {
		return nil, errors.Join(errs...)
	}
	tmp, remove, err := scratch.Dir("proofmill-cleanup-")
	if err != nil {
		return nil, errors.Join(append(errs, err)...)
	}
	defer remove()
	const refBase = "refs/" + proofmill.Name + "/base"
	_, broken := git(ctx, tmp, nil, nil, "init", "--quiet", "--bare")
	if broken == nil {
		_, broken = git(ctx, tmp, env, nil, "fetch", "--quiet", "--no-tags", "--", remote, "+refs/heads/"+base+":"+refBase)
	}
	var out []Leftover
	for _, b := range left {
		who, err := "", broken
		if err == nil {
			who, err = foreign(ctx, tmp, env, remote, b.Branch, refBase)
		}
		switch {
		case err != nil:
			b.Kept = "its commits cannot be read: " + short(err, secrets)
		case who != "":
			b.Kept = "commit " + who[:12] + " is by somebody else"
		}
		out = append(out, b.Leftover)
	}
	return out, errors.Join(errs...)
}

// abandoned says whether every request of the branch is closed without a merge. The log does not know a
// request that a person opened from the same branch, so the forge is asked for one, and so are the requests
// whose head is the commit of the branch: Gitea names only one request of a branch.
func (b *pushed) abandoned(ctx context.Context, f ports.Forge, base string, same []string) (bool, error) {
	var ids []string
	for _, q := range b.requests {
		if q.id == "" {
			return false, fmt.Errorf("the number of the request %s cannot be told", q.url)
		}
		ids = append(ids, q.id)
	}
	other, err := f.Find(ctx, b.Repo, base, b.Branch)
	if err == nil && other.ID != "" {
		ids = append(ids, other.ID)
	} else if err != nil && !errors.Is(err, ports.ErrNotFound) {
		return false, err
	}
	ids = append(ids, same...)
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		state, err := stateOf(ctx, f, b.Repo, id)
		if err != nil {
			return false, err
		}
		if state != "closed" {
			return false, nil
		}
	}
	return true, nil
}

func stateOf(ctx context.Context, f ports.Forge, repo, id string) (string, error) {
	var state string
	var err error
	if x, ok := f.(Landed); ok { // one call, and State also reads the CI and the reviews
		var l ports.Landing
		l, err = x.Landed(ctx, repo, id)
		state = l.State
	} else {
		var s ports.RequestState
		s, err = f.State(ctx, repo, id)
		state = s.State
	}
	if err == nil && !slices.Contains([]string{"open", "merged", "closed"}, state) {
		err = fmt.Errorf("the forge does not say whether request %s is open", id)
	}
	return state, err
}

// foreign returns the newest commit that is on the branch, not on its base, and not by the factory, or "".
func foreign(ctx context.Context, dir string, env []string, remote, branch, base string) (string, error) {
	const head = "refs/" + proofmill.Name + "/head"
	if _, err := git(ctx, dir, env, nil, "fetch", "--quiet", "--no-tags", "--", remote, "+refs/heads/"+branch+":"+head); err != nil {
		return "", err
	}
	log, err := patch.Git(ctx, dir, nil, nil, "log", "--format=%H|%ae|%ce|", base+".."+head)
	if err != nil {
		return "", err
	}
	const factory = "proofmill@localhost|proofmill@localhost|"
	for _, l := range strings.Split(strings.TrimSuffix(string(log), "\n"), "\n") {
		if id, who, ok := strings.Cut(l, "|"); ok && who != factory {
			return id, nil
		}
	}
	return "", nil
}
