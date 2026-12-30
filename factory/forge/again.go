package forge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/itumor/proofmill/factory/ports"
)

// Rerun starts the failed checks of a commit on the default branch once more.
func (f *Forge) Rerun(ctx context.Context, repo, commit string) error {
	if !fullSHA.MatchString(commit) {
		return fmt.Errorf("%q is not a full commit id", commit)
	}
	k, ok := f.kind.(interface {
		rerun(ctx context.Context, repo, commit string) error
	})
	if !ok { // Gitea has no call for it
		return ports.ErrNoRerun
	}
	err := k.rerun(ctx, repo, commit)
	// A refusal stays one. Everything else, such as a server that is away, is worth another question.
	if h := (*httpError)(nil); errors.As(err, &h) && h.code/100 == 4 && h.code != http.StatusTooManyRequests || errors.Is(err, ports.ErrNotFound) {
		return fmt.Errorf("%w: %w", ports.ErrNoRerun, err)
	}
	return err
}

func (g github) rerun(ctx context.Context, repo, commit string) error {
	var a struct {
		Runs []struct {
			ID         int64
			Conclusion string
		} `json:"workflow_runs"`
	}
	if err := g.do(ctx, "GET", "/repos/"+repo+"/actions/runs?per_page=100&head_sha="+commit, nil, &a); err != nil {
		return err
	}
	n := 0
	for _, r := range a.Runs {
		if r.Conclusion == "" { // one of its jobs may have failed already, but GitHub repeats only a run that has ended
			return ports.ErrRunning
		}
	}
	for _, r := range a.Runs {
		if r.Conclusion != "failure" && r.Conclusion != "timed_out" && r.Conclusion != "cancelled" {
			continue
		}
		if err := g.do(ctx, "POST", fmt.Sprintf("/repos/%s/actions/runs/%d/rerun-failed-jobs", repo, r.ID), nil, nil); err != nil {
			return err
		}
		n++
	}
	if n == 0 { // the check comes from an app or a commit status
		return ports.ErrNoRerun
	}
	return nil
}

func (g gitlab) rerun(ctx context.Context, repo, commit string) error {
	r, _, err := g.commit(ctx, repo, commit)
	if err != nil {
		return err
	}
	p := r.raw.(mergeRequest).HeadPipeline
	if p == nil {
		return ports.ErrNoRerun
	}
	return g.do(ctx, "POST", fmt.Sprintf("%s/pipelines/%d/retry", project(repo), p.ID), nil, nil)
}

var (
	stamp   = regexp.MustCompile(`(?m)^\x{feff}?\d{4}-\d\d-\d\dT[\d:.]+Z ?`)
	colours = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
)

// jobLogs returns the end of the log of each failed job of GitHub Actions. The summary of a check, which ci
// reads, is empty for them. What cannot be read is left out: the names of the checks are known all the same.
func (g github) jobLogs(ctx context.Context, repo, commit string) (out string) {
	var a struct {
		Runs []struct {
			ID               int64
			Name, Conclusion string
			App              struct{ Slug string }
		} `json:"check_runs"`
	}
	if g.do(ctx, "GET", "/repos/"+repo+"/commits/"+commit+"/check-runs?per_page=100", nil, &a) != nil {
		return ""
	}
	n := 0
	for _, r := range a.Runs {
		if r.App.Slug != "github-actions" || r.Conclusion != "failure" && r.Conclusion != "timed_out" {
			continue
		}
		if n++; n > 3 {
			break
		}
		text := colours.ReplaceAllString(stamp.ReplaceAllString(g.jobLog(ctx, repo, r.ID), ""), "")
		if i := strings.LastIndex(text, "##[error]"); i >= 0 { // the steps after it only clean up
			line, _, _ := strings.Cut(text[i:], "\n")
			text = text[:i] + line
		}
		if text = strings.TrimSpace(tail(g.clean(text), 3<<10)); text != "" {
			out += "job " + r.Name + ":\n" + text + "\n"
		}
	}
	return out
}

// jobLog follows the one redirect to the storage of the logs, without our credential.
func (g github) jobLog(ctx context.Context, repo string, job int64) string {
	get := func(address, auth string) *http.Response {
		req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			return nil
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := g.http.Do(req)
		if err != nil {
			return nil
		}
		return resp
	}
	resp := get(fmt.Sprintf("%s/repos/%s/actions/jobs/%d/logs", g.api, repo, job), g.auth)
	if resp != nil && resp.StatusCode == http.StatusFound {
		resp.Body.Close()
		to, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || to.Scheme != "https" && !strings.HasPrefix(to.String(), g.api) {
			return ""
		}
		resp = get(to.String(), "")
	}
	if resp == nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return ""
	}
	return string(b)
}
