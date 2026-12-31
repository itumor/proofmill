// Package memory keeps lessons as reviewed files in git (feature 10).
//
// Lessons live in a repo of their own, on the same forge as the code:
//
//	lessons/<owner>/<repo>/<name>.md           the lesson
//	lessons/<owner>/<repo>/<name>.replay.json  the job that shows whether it helps
//
// Only what a person merged to the default branch of that repo is ever used. Everything else, from a
// ticket, a log or a branch, is hostile text. The lessons are not in the repo of the code, so a
// change there cannot add one, and switching the feature off takes them away completely.
//
//	features:
//	  memory: { on: true, repo: team/lessons }
package memory

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/provider"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

const (
	maxLessons = 20
	maxText    = 4 << 10
)

// Keeper is the whole port: the router needs only Recall, the lesson command needs the rest.
type Keeper interface {
	ports.Memory
	// Propose gives a lesson a place. Nothing uses it before a person merges it.
	Propose(ctx context.Context, repo, job, text string) (path, content string, err error)
	// Judge decides from replays with and without the lesson.
	Judge(ctx context.Context, path string, with, without []bool) (decision, reason string, err error)
}

func init() {
	// The router asks for ports.Memory, so that is the registered type.
	ports.Register("memory", "builtin", func(e ports.Env) (ports.Memory, error) { return builtin{e}, nil })
	ports.Register("memory", "exec", func(e ports.Env) (ports.Memory, error) {
		p, err := provider.New(e)
		return external{p}, err
	})
}

type builtin struct{ env ports.Env }

func store(e ports.Env) string {
	s, _ := e.Settings["repo"].(string)
	return s
}

// Recall returns the merged lessons for a repo. Without a lessons repo there are none.
func (b builtin) Recall(ctx context.Context, repo string, _ contract.Ticket) ([]ports.Lesson, error) {
	from := store(b.env)
	if from == "" {
		return nil, nil
	}
	f, err := router.Forge(b.env)
	if err != nil {
		return nil, err
	}
	tmp, remove, err := scratch.Dir("proofmill-lessons-")
	if err != nil {
		return nil, err
	}
	defer remove()
	files, secrets, err := read(ctx, f, from, repo, tmp)
	if err != nil {
		return nil, err
	}
	var out []ports.Lesson
	skip := func(name, why string) error {
		return b.env.Record("lesson.skipped", "", map[string]string{"path": name, "reason": why})
	}
	for _, x := range files {
		if !strings.HasSuffix(x.Path, ".md") {
			continue
		}
		why := problem(x.Text, secrets)
		if why == "" && len(out) == maxLessons {
			why = fmt.Sprintf("there are more than %d lessons", maxLessons)
		}
		if why == "" {
			out = append(out, x)
		} else if err := skip(x.Path, why); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func problem(text string, secrets []string) string {
	switch {
	case strings.TrimSpace(text) == "":
		return "it is empty"
	case len(text) > maxText:
		return fmt.Sprintf("it has more than %d bytes", maxText)
	case !utf8.ValidString(text):
		return "it is no text"
	}
	// Who reviews a lesson does not see these characters, and a model reads them.
	seen := strings.NewReplacer("\r\n", "\n", "\ufe0f", "").Replace(text)
	if router.Visible(seen) != seen || strings.Contains(seen, "\r") {
		return "it contains characters that nobody can see"
	}
	if kind := patch.FindSecret([]byte(text), secrets); kind != "" {
		return "it contains a " + kind
	}
	return ""
}

func folder(repo string) string { return "lessons/" + repo + "/" }

// read returns the regular files of a repo's folder on the default branch. It checks nothing out,
// so a symbolic link is never followed.
func read(ctx context.Context, f ports.Forge, from, repo, tmp string) ([]ports.Lesson, []string, error) {
	if path.Clean(repo) != repo || strings.HasPrefix(repo, "/") || strings.HasPrefix(repo, "..") {
		return nil, nil, fmt.Errorf("%q is no repo", repo)
	}
	base, err := f.Base(ctx, from)
	if err != nil {
		return nil, nil, fmt.Errorf("lessons repo: %w", err)
	}
	url, env, secrets := f.Remote(from)
	dir := filepath.Join(tmp, "lessons.git")
	if _, err := patch.Git(ctx, tmp, env, nil, "clone", "--quiet", "--bare", "--depth", "1", "--no-tags", "--branch", base, "--", url, dir); err != nil {
		return nil, nil, err
	}
	list, err := patch.Git(ctx, dir, nil, nil, "ls-tree", "-z", "HEAD", "--", folder(repo))
	if err != nil {
		return nil, nil, err
	}
	var out []ports.Lesson
	for _, line := range strings.Split(strings.TrimSuffix(string(list), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(line, "\t")
		m := strings.Fields(meta)
		if !ok || len(m) != 3 || !strings.HasPrefix(m[0], "100") {
			continue
		}
		text, err := patch.Git(ctx, dir, nil, nil, "cat-file", "blob", m[2])
		if err != nil {
			return nil, nil, err
		}
		out = append(out, ports.Lesson{Path: name, Text: string(text)})
	}
	return out, secrets, nil
}

func (builtin) Propose(_ context.Context, repo, job, text string) (string, string, error) {
	text = strings.TrimSpace(text) + "\n"
	name := strings.Trim(noName.ReplaceAllString(strings.ToLower(job), "-"), "-")
	return folder(repo) + name + "-" + provider.Key(text)[:6] + ".md", text, nil
}

// Judge keeps a lesson only when jobs do better with it. No difference means that it costs room in
// every plan and gives nothing back.
func (builtin) Judge(_ context.Context, _ string, with, without []bool) (string, string, error) {
	count := func(l []bool) (n int) {
		for _, ok := range l {
			if ok {
				n++
			}
		}
		return n
	}
	w, o := count(with), count(without)
	reason := fmt.Sprintf("%d of %d replays passed with the lesson, %d of %d without it", w, len(with), o, len(without))
	if w*len(without) > o*len(with) && 2*w > len(with) {
		return "keep", reason, nil
	}
	return "remove", reason, nil
}

type external struct{ p *provider.Program }

func (x external) call(ctx context.Context, verb string, in, out any) error {
	return x.p.Call(ctx, "memory", verb, provider.Key(verb, in, time.Now().UnixNano()), in, out)
}

func (x external) Recall(ctx context.Context, repo string, t contract.Ticket) ([]ports.Lesson, error) {
	var out struct{ Lessons []ports.Lesson }
	if err := x.call(ctx, "recall", map[string]any{"repo": repo, "ticket": t}, &out); err != nil {
		return nil, err
	}
	for _, l := range out.Lessons {
		if why := problem(l.Text, nil); why != "" {
			return nil, fmt.Errorf("external lesson %s: %s", l.Path, why)
		}
	}
	if len(out.Lessons) > maxLessons {
		return nil, fmt.Errorf("the external memory returned more than %d lessons", maxLessons)
	}
	return out.Lessons, nil
}

func (x external) Propose(ctx context.Context, repo, job, text string) (string, string, error) {
	var out struct{ Path, Content string }
	err := x.call(ctx, "propose", map[string]string{"repo": repo, "job": job, "text": text}, &out)
	return out.Path, out.Content, err
}

func (x external) Judge(ctx context.Context, name string, with, without []bool) (string, string, error) {
	var out struct{ Decision, Reason string }
	err := x.call(ctx, "judge", map[string]any{"path": name, "with": with, "without": without}, &out)
	return out.Decision, out.Reason, err
}

var noName = regexp.MustCompile(`[^a-z0-9]+`)

var fileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.md$`)

// validPath makes sure that a proposal lands in the folder of its repo.
func validPath(repo, name string) error {
	dir, file := path.Split(name)
	if dir != folder(repo) || !fileName.MatchString(file) {
		return fmt.Errorf("%q is no place for a lesson about %s", name, repo)
	}
	return nil
}

func keeper(e ports.Env) (Keeper, error) {
	m, ok, err := ports.One[ports.Memory](e, "memory")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("feature memory is off")
	}
	k, ok := m.(Keeper)
	if !ok {
		return nil, errors.New("this memory provider cannot propose or judge")
	}
	return k, nil
}

func replayFile(lesson string) string { return strings.TrimSuffix(lesson, ".md") + ".replay.json" }

func names(files []ports.Lesson) []string {
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".md") {
			out = append(out, f.Path)
		}
	}
	slices.Sort(out)
	return out
}
