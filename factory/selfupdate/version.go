package selfupdate

import (
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// revision returns the commit that a program was built from.
func revision(program string) (string, error) {
	info, err := buildinfo.ReadFile(program)
	if err != nil {
		return "", err
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value, nil
		}
	}
	return "", fmt.Errorf("%s does not say which commit it was built from: build it in a clone of the repo", program)
}

// newer returns the newest commit of the main branch that contains the commit old, was never taken back
// and has only green checks. Without one it returns "" and why.
func (u *updater) newer(ctx context.Context, old string) (sha, why string, err error) {
	repo := filepath.Join(u.dir, "source")
	// Both can be done again after a crash.
	if _, err := command(ctx, u.dir, "git", "init", "-q", repo); err != nil {
		return "", "", err
	}
	main := "refs/remotes/origin/" + u.Branch
	if _, err := command(ctx, repo, "git", "fetch", "-q", "--no-tags", "--", u.Source, "+refs/heads/"+u.Branch+":"+main); err != nil {
		return "", "", err
	}
	if _, err := command(ctx, repo, "git", "merge-base", "--is-ancestor", old, main); err != nil {
		return "", "", fmt.Errorf("the factory runs commit %.12s, which is not on %s, so a person has to update it once: %w", old, u.Branch, err)
	}
	// Only few, because each one costs two calls, and GitHub allows 60 in an hour without a token.
	list, err := command(ctx, repo, "git", "rev-list", "--first-parent", "--ancestry-path", "--max-count=5", old+".."+main)
	if err != nil {
		return "", "", err
	}
	why = "there is no newer version"
	for sha := range strings.FieldsSeq(list) {
		if slices.Contains(u.s.Bad, sha) {
			why = "the newer version was taken back before"
			continue
		}
		if why, err = green(ctx, u.Checks+"/commits/"+sha, u.MinChecks); err != nil || why == "" {
			return sha, "", err
		}
		why = fmt.Sprintf("commit %.12s: %s", sha, why)
	}
	return "", why, nil
}

// green returns "" when every check of a commit on GitHub has passed and there are at least enough.
func green(ctx context.Context, commit string, enough int) (why string, err error) {
	passed := 0
	for page, seen := 1, 0; ; page++ {
		var runs struct {
			Total int                                         `json:"total_count"`
			Runs  []struct{ Name, Status, Conclusion string } `json:"check_runs"`
		}
		if err := get(ctx, fmt.Sprintf("%s/check-runs?per_page=100&page=%d", commit, page), &runs); err != nil {
			return "", err
		}
		for _, r := range runs.Runs {
			switch {
			case r.Status != "completed":
				return "the check " + r.Name + " still runs", nil
			case r.Conclusion == "success":
				passed++
			case r.Conclusion != "neutral" && r.Conclusion != "skipped":
				return "the check " + r.Name + " ended with " + r.Conclusion, nil
			}
		}
		if seen += len(runs.Runs); seen >= runs.Total {
			break
		}
		if len(runs.Runs) == 0 {
			return "not every check can be read", nil
		}
	}
	var old struct { // the older kind of check
		State string
		Total int `json:"total_count"`
	}
	if err := get(ctx, commit+"/status", &old); err != nil {
		return "", err
	}
	if old.Total > 0 && old.State != "success" {
		return "its commit status is " + old.State, nil
	}
	if passed += old.Total; passed < enough {
		return fmt.Sprintf("only %d of %d checks have passed", passed, enough), nil
	}
	return "", nil
}

func get(ctx context.Context, url string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	if token := os.Getenv("PROOFMILL_UPDATE_TOKEN"); token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	a, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer a.Body.Close()
	if a.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, a.Status)
	}
	return json.NewDecoder(io.LimitReader(a.Body, 32<<20)).Decode(v)
}

// build makes the program of a commit. Nothing of the commit runs here.
func (u *updater) build(ctx context.Context, sha, to string) error {
	repo := filepath.Join(u.dir, "source")
	if _, err := command(ctx, repo, "git", "checkout", "-q", "--detach", sha); err != nil {
		return err
	}
	if _, err := command(ctx, repo, "go", "build", "-trimpath", "-buildvcs=true", "-o", to, "./cmd/sortie"); err != nil {
		return err
	}
	if is, err := revision(to); err != nil || is != sha {
		return errors.Join(fmt.Errorf("the program was built from %q and not from %s", is, sha), err)
	}
	return nil
}

func command(ctx context.Context, dir, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	// Without a name, Git asks the network for the one of this computer, and that takes 5 seconds without an answer.
	c.Dir, c.Env = dir, append(os.Environ(), "CGO_ENABLED=0", "GIT_TERMINAL_PROMPT=0", "GIT_COMMITTER_NAME=proofmill", "GIT_COMMITTER_EMAIL=proofmill@localhost")
	var problem strings.Builder
	c.Stderr = &problem
	out, err := c.Output()
	if err != nil {
		text := strings.TrimSpace(problem.String())
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, text[max(0, len(text)-2000):])
	}
	return string(out), nil
}
