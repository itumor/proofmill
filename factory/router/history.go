package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/results"
)

// History lets gitleaks look once at the whole history of each repo of the project. What it finds is a matter for a
// person and stops no job, and neither does a scan that does not work. The next run tries that one again.
func (r *Router) History(ctx context.Context) error {
	if !r.cfg.Feature("audit").On { // nobody could know tomorrow that it is done
		return nil
	}
	r.busy(1) // a long history takes its time
	defer r.busy(-1)
	var errs []error
	for _, repo := range r.route.To.Repos {
		recs, err := r.log.Records() // again, because another project can have the same repo
		if err != nil {
			return err
		}
		where := r.where(repo)
		last := results.Scanned(recs, where)
		if last != nil && last.Reason == "" {
			continue
		}
		base, err := r.forge.Base(ctx, repo)
		if err != nil { // doctor names a forge that does not answer
			errs = append(errs, fmt.Errorf("%s: %s", repo, r.short(err)))
			continue
		}
		list, err := r.old(ctx, repo, base)
		if errors.Is(err, outgoing.ErrEmpty) {
			continue // the first commit will come from somebody, and then there is something to scan
		} else if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if err != nil {
			why := r.short(err)
			errs = append(errs, fmt.Errorf("%s: %s", repo, why))
			if last == nil || last.Reason != why { // the same again is no event
				err = r.record(results.HistoryFailed, "", results.History{Repo: repo, Where: where, Reason: why})
			} else {
				err = nil
			}
		} else {
			err = r.record(results.HistoryScanned, "", results.NewHistory(repo, where, list))
		}
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	return errors.Join(errs...)
}

func (r *Router) short(err error) string {
	why := oneLine(Visible(patch.Hide(err.Error(), r.known())))
	if len(why) > 300 {
		why = strings.ToValidUTF8(why[:300], "") + " [cut]"
	}
	return why
}

func (r *Router) old(ctx context.Context, repo, base string) (out []results.OldSecret, err error) {
	url, env, _ := r.forge.Remote(repo)
	list, err := r.scan.History(ctx, url, env, base)
	for _, f := range list {
		out = append(out, results.OldSecret{Rule: f.Rule, File: cmp.Or(f.File, f.What), Commit: f.Commit})
	}
	return out, err
}
