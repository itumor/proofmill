package checks

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

// Together runs the acceptance checks of a plan with the patched copies of all its repos in
// repos/<name> of one tree. Each check starts in the folder of its repo, and a check without a repo
// runs in each one. As for one repo, test files come from the base and a check has to be able to fail.
func (r tests) Together(ctx context.Context, repos []ports.CheckIn) (out [][]contract.Evidence, _ contract.Usage, err error) {
	names, err := folders(repos)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	dir, remove, err := scratch.Dir("proofmill-together-")
	if err != nil {
		return nil, contract.Usage{}, err
	}
	defer remove()
	out = make([][]contract.Evidence, len(repos))
	base, now := filepath.Join(dir, "base"), filepath.Join(dir, "new")
	changes, notes := make([]*change, len(repos)), make([]string, len(repos))
	for i, in := range repos {
		stop := func(e contract.Evidence) ([][]contract.Evidence, contract.Usage, error) {
			e.Name = ports.OfRepo(in.Repo, e.Name)
			out[i] = append(out[i], e)
			return out, contract.Usage{}, nil
		}
		c, err := read(ctx, in.Clone)
		if err != nil {
			return nil, contract.Usage{}, err
		}
		if f := c.trick(); f != "" {
			return stop(failed("file names", "the file name %q can take the place of another file", f))
		}
		// git writes an index beside each export, so each one is made outside the tree and moved in.
		was, err := c.export(ctx, dir, fmt.Sprintf("base-%d", i), c.base)
		if err != nil {
			return nil, contract.Usage{}, err
		}
		list, err := r.used(c, was)
		if err != nil {
			return stop(failed("repo checks", "%v", err))
		}
		patterns := testFiles(list)
		edited, _ := c.touched(patterns)
		is, err := c.export(ctx, dir, fmt.Sprintf("new-%d", i), c.restored(patterns, true))
		if err != nil {
			return nil, contract.Usage{}, err
		}
		if err := place(base, names[i], was); err != nil {
			return nil, contract.Usage{}, err
		}
		if err := place(now, names[i], is); err != nil {
			return nil, contract.Usage{}, err
		}
		changes[i], notes[i] = c, original(edited)
	}
	for i, in := range repos {
		s := sideBySide(ctx, dir, base, names, changes, i)
		s.now, s.note, s.none = now, ", with all repos of the plan together"+notes[i], ports.OfRepo(in.Repo, "acceptance checks")
		s.name = func(check string) string { return ports.OfRepo(in.Repo, check) }
		ev, ok, err := r.accept(ctx, in, s)
		if out[i] = ev; err != nil || !ok {
			return out, contract.Usage{}, err
		}
	}
	return out, contract.Usage{}, nil
}

// sideBySide is what the checks of repo i run against before the change, when all repos stand in base.
func sideBySide(ctx context.Context, dir, base string, names []string, changes []*change, i int) state {
	s := state{id: "together", base: base, start: "cd " + quote("repos/"+names[i]) + " || exit 1\n"}
	for i, c := range changes {
		s.id += "\x00" + names[i] + "\x00" + c.baseID
	}
	s.broken = func(text string) (string, error) {
		all, err := os.MkdirTemp(dir, "all-")
		if err != nil {
			return "", err
		}
		for i, c := range changes {
			tree, err := c.broken(ctx, dir, text)
			if err != nil {
				return "", err
			}
			if err := place(all, names[i], tree); err != nil {
				return "", err
			}
		}
		return all, nil
	}
	return s
}

// folders names the folder of each repo: the last part of its name, or the whole name with a dash for
// each slash when two repos end alike.
func folders(repos []ports.CheckIn) ([]string, error) {
	for _, name := range []func(string) string{path.Base, func(repo string) string { return strings.ReplaceAll(repo, "/", "-") }} {
		var out []string
		seen := map[string]bool{}
		for _, in := range repos {
			n := name(in.Repo)
			if key := strings.ToLower(n); key != "" && key != "." && key != ".." && key != "/" && key != ".git" { // git data does not reach a sandbox
				seen[key] = true
			}
			out = append(out, n)
		}
		if len(seen) == len(repos) {
			return out, nil
		}
	}
	return nil, ports.Final(fmt.Errorf("the repos of the plan cannot stand side by side, because two of their names are alike"))
}

// place moves a tree to repos/<name> of all.
func place(all, name, tree string) error {
	if err := os.MkdirAll(filepath.Join(all, "repos"), 0o700); err != nil {
		return err
	}
	return os.Rename(tree, filepath.Join(all, "repos", name))
}

// quote makes one word of s for a shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
