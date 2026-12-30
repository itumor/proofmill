package checks

import (
	"context"
	"fmt"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// scenarios returns the files that the base lists as acceptance scenarios.
func scenarios(list []packs.Pack) []string {
	var out []string
	for _, p := range list {
		out = append(out, p.Scenarios...)
	}
	return out
}

// spoiled names each scenario that cannot be trusted to be the one a person wrote: the change
// touches it, or the base has no such file. The base is where the list comes from.
func (r tests) spoiled(c *change, files []string) []contract.Evidence {
	if !r.scenarios {
		return nil
	}
	var out []contract.Evidence
	for _, f := range files {
		was, now, why := c.base[f], c.now[f], ""
		switch {
		case !strings.HasPrefix(was, "100"): // missing, a folder, a link or a submodule
			why = "the base has no regular file with this name"
		case now == "":
			why = "the change moves or deletes this scenario, and only a person may do that"
		case now != was:
			why = "the change edits this scenario, and only a person may do that"
		default:
			continue
		}
		out = append(out, failed("scenario: "+f, "%s", why))
	}
	return out
}

// play runs every scenario in the patched tree, also after one that fails. The evidence has the
// output of a scenario and never its source.
func (r tests) play(ctx context.Context, in ports.CheckIn, tree string, files []string) ([]contract.Evidence, error) {
	var out []contract.Evidence
	for _, f := range files {
		e := contract.Evidence{Name: "scenario: " + f, Result: "skipped", Summary: "scenarios are off in the settings"}
		if r.scenarios {
			o, err := r.run(ctx, in, tree, shell{run: "sh '" + strings.ReplaceAll(f, "'", `'\''`) + "'"})
			if err != nil {
				return out, err
			}
			e.Result, e.Summary, e.Log = "passed", fmt.Sprintf("exit code %d", o.exit), o.log
			if o.exit != 0 {
				e.Result = "failed"
			}
		}
		out = append(out, e)
	}
	return out, nil
}
