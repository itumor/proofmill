package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
)

type place struct {
	ports.Forge
	url string
}

func (p place) Remote(string) (url string, env, secrets []string) { return p.url, nil, nil }

// A run that starts anew in the same second makes the same commit once more. It is on the branch
// already, so there is nothing that a new commit has to follow.
func TestTheSameCommitOnceMore(t *testing.T) {
	dir := t.TempDir()
	clone, remote := filepath.Join(dir, "0.git"), filepath.Join(dir, "remote.git")
	git := func(at string, stdin string, args ...string) string {
		t.Helper()
		out, err := patch.Git(t.Context(), dir, append([]string{"GIT_DIR=" + at}, identity...), []byte(stdin), args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(out))
	}
	for _, at := range []string{clone, remote} {
		git(at, "", "init", "--quiet", "--bare", at)
	}
	tree := func(text string) string {
		return git(clone, "100644 blob "+git(clone, text, "hash-object", "-w", "--stdin")+"\ta\n", "mktree")
	}
	base := git(clone, "", "commit-tree", "-m", "base", tree("1"))
	work := git(clone, "", "commit-tree", "-m", "work", "-p", base, tree("2"))
	next := git(clone, "", "commit-tree", "-m", "next", "-p", base, tree("3"))
	j := &job{Router: &Router{}}
	j.forge = place{url: "file://" + remote}
	j.ticket.Key = "T-1"
	ref := "refs/heads/" + j.branch()
	git(clone, "", "push", "--quiet", remote, work+":"+ref)

	b := &box{Title: "T-1: work", Old: map[string][]string{"a/b": {work}}, Units: []boxUnit{{Repo: "a/b", Git: "0.git", Commit: work}}}
	if err := j.push(t.Context(), dir, b, 0); err != nil {
		t.Error("the same commit:", err)
	}
	// An earlier version left the finished work like this: the commit is there, its parent is hidden.
	git(clone, "", "fetch", "--quiet", "--depth", "1", "file://"+remote, ref)
	if err := j.push(t.Context(), dir, b, 0); err != nil {
		t.Error("the same commit without its parent:", err)
	}
	if on := git(remote, "", "rev-parse", ref); on != work || b.Units[0].Commit != work {
		t.Error("the branch or the finished work moved to another commit")
	}
	// Control: another commit still follows the old one.
	if err := os.Remove(filepath.Join(clone, "shallow")); err != nil {
		t.Fatal("the parent was not hidden:", err)
	}
	b.Units[0].Commit = next
	if err := j.push(t.Context(), dir, b, 0); err != nil {
		t.Fatal("another commit:", err)
	}
	if on := git(remote, "", "rev-parse", ref); on != b.Units[0].Commit || git(remote, "", "rev-parse", on+"^2") != work || git(remote, "", "rev-parse", on+"^{tree}") != tree("3") {
		t.Error("the new commit does not follow the old one")
	}
	if _, err := os.Stat(filepath.Join(dir, "job.json")); err != nil {
		t.Error("the new commit is not stored:", err)
	}
}
