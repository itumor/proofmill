package web

import (
	"fmt"
	"os"
	"time"

	"github.com/itumor/proofmill/factory/quota"
)

// limitRow is one limit of a provider as the pages show it.
type limitRow struct {
	quota.Limit
	Old bool   // the window started again after the report
	Age string // of the report
}

func limitRows(list []quota.Limit, key bool, now time.Time) (out []limitRow) {
	for _, l := range list {
		if l.Key == key {
			out = append(out, limitRow{l, !key && l.Over(now), age(now.Sub(l.Seen))})
		}
	}
	return out
}

// nearLimits are the subscriptions that are nearly used up. The first page also works without them.
func (s *server) nearLimits(now time.Time) []limitRow {
	list, err := quota.Newest(s.env.Data, now)
	if err != nil {
		fmt.Fprintln(os.Stderr, "panel: the limits of the providers:", err)
	}
	return limitRows(quota.Near(list, now), false, now)
}
