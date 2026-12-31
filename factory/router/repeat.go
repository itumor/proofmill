package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/patch"
)

// repeats begins the reason of a job that made a refused patch again. The package results knows it too.
const repeats = "repeat_stop: "

// repeated remembers the refused patch of u, and returns the reason to stop when the job made the same
// one before, or "". Finished work has a request or gets one, and its CI can fail by chance, so a
// repair of it is never a repeat.
func (j *job) repeated(ctx context.Context, u *unit, step, why string) (string, error) {
	if !j.route.StopsRepeats() || j.box != nil {
		return "", nil
	}
	sum, err := u.meaning(ctx)
	if err != nil {
		return "", err
	}
	earlier := slices.Index(j.seen[u.repo], sum) + 1
	if j.seen == nil {
		j.seen = map[string][]string{}
	}
	j.seen[u.repo] = append(j.seen[u.repo], sum) // also over a new plan, which begins with a new unit
	if earlier == 0 {
		return "", nil
	}
	try := len(j.seen[u.repo])
	if err := j.record("repeat", j.ticket.Key, map[string]any{"step": step, "repo": u.repo, "try": try, "earlier": earlier, "patch_sha256": patch.Sum(u.patch)}); err != nil {
		return "", err
	}
	return fmt.Sprintf("%stry %d made the same patch as try %d; %s", repeats, try, earlier, why), nil
}

// side is a changed file before or after the change.
type side struct{ mode, id string }

// meaning is a sum of the files that the last patch of u changes, without their whitespace. The text of
// the patch is no use for that: its index and @@ lines change with the whitespace too. A file in which
// only whitespace changed does not count. It reads the index that patch.Diff left next to the tree,
// because a patch that was refused early is not in the clone.
func (u *unit) meaning(ctx context.Context) (string, error) {
	env := []string{"GIT_DIR=" + filepath.Join(u.clone, ".git"), "GIT_WORK_TREE=" + u.tree, "GIT_INDEX_FILE=" + filepath.Join(u.tree, "..", "index")}
	raw, err := patch.Git(ctx, u.tree, env, nil, "diff", "--cached", "--raw", "-z", "--no-abbrev", "--no-renames", "HEAD")
	if err != nil {
		return "", err
	}
	type file struct {
		name     string
		old, now side
	}
	var files []file
	var ask bytes.Buffer
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		m := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(m) < 5 {
			return "", fmt.Errorf("cannot read the change list")
		}
		f := file{fields[i+1], side{m[0], m[2]}, side{m[1], m[3]}}
		files = append(files, f)
		for _, s := range []side{f.old, f.now} {
			if s.isFile() {
				fmt.Fprintln(&ask, s.id)
			}
		}
	}
	var blobs []byte
	if ask.Len() > 0 {
		if blobs, err = patch.Git(ctx, u.tree, env, ask.Bytes(), "cat-file", "--batch"); err != nil {
			return "", err
		}
	}
	// text returns the next file of the answer, which has the order of the question.
	text := func(s side) ([]byte, error) {
		if !s.isFile() {
			return []byte(s.id), nil
		}
		head, rest, _ := bytes.Cut(blobs, []byte("\n"))
		h := strings.Fields(string(head))
		if len(h) != 3 {
			return nil, fmt.Errorf("git does not show %s: %s", s.id, head)
		}
		size, err := strconv.Atoi(h[2])
		if err != nil || size < 0 || size >= len(rest) {
			return nil, fmt.Errorf("git does not show %s: %s", s.id, head)
		}
		blobs = rest[size+1:]
		if b := rest[:size]; bytes.IndexByte(b, 0) >= 0 {
			return b, nil // no text, so each byte counts
		} else {
			return bytes.Join(bytes.Fields(b), nil), nil
		}
	}
	all := sha256.New()
	for _, f := range files {
		old, err := text(f.old)
		if err != nil {
			return "", err
		}
		now, err := text(f.now)
		if err != nil {
			return "", err
		}
		if f.old.mode == f.now.mode && bytes.Equal(old, now) {
			continue
		}
		fmt.Fprintf(all, "%q %s %x\n", f.name, f.now.mode, sha256.Sum256(now))
	}
	return fmt.Sprintf("%x", all.Sum(nil)), nil
}

// isFile says whether git holds the content: not for a file that is not there, nor for a submodule.
func (s side) isFile() bool { return s.mode != "000000" && s.mode != "160000" }
