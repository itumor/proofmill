package forge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/itumor/proofmill/factory/ports"
)

// BotRequests returns the open requests of these accounts whose CI failed. A login that only looks like one
// of them, for example with other capital letters, is another account. A canceled CI proves nothing, so it is
// no failure here. One request that cannot be read does not hide the others.
func (f *Forge) BotRequests(ctx context.Context, repo string, accounts []string) ([]ports.BotRequest, error) {
	list, err := f.opened(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []ports.BotRequest
	var errs []error
	for _, r := range list {
		if r.author == "" || !slices.Contains(accounts, r.author) {
			continue
		}
		one, failed, err := f.failing(ctx, repo, r)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.URL, err))
		} else if failed {
			out = append(out, one)
		}
	}
	return out, errors.Join(errs...)
}

func (f *Forge) failing(ctx context.Context, repo string, listed request) (out ports.BotRequest, failed bool, err error) {
	// A list can be some minutes old, and the one of GitLab does not have the pipeline.
	r, err := f.get(ctx, repo, listed.ID)
	if err != nil || r.state != "open" || r.author != listed.author || !fullSHA.MatchString(r.Head) {
		return out, false, err
	}
	state, log, _, err := f.ci(ctx, repo, r)
	if err != nil || state != "failed" {
		return out, false, err
	}
	if g, ok := f.kind.(github); ok {
		log += g.jobLogs(ctx, repo, r.Head)
	}
	return ports.BotRequest{Request: r.Request, Author: r.author, Title: r.title, Body: r.body, Branch: r.branch, Base: r.base, CILog: f.clean(log)}, true, nil
}
