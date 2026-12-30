package trace

import (
	"fmt"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/quota"
)

func TestTheOutputOfClaudeCodeHoldsItsLimits(t *testing.T) {
	data := t.TempDir()
	ctx, _, _ := watched(t, data, 0)
	w := Begin(ctx, "writer")
	fmt.Fprintf(w, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":%d,"rateLimitType":"seven_day","utilization":0.81}}`+"\n", time.Now().Add(time.Hour).Unix())
	fmt.Fprintln(w, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","utilization":81}}`)
	got, err := quota.Newest(data, time.Now())
	if err != nil || len(got) != 1 || got[0].Provider != quota.Claude || got[0].Window != quota.Week || got[0].Percent() != 81 {
		t.Error(err, got)
	}
	Begin(t.Context(), "writer").Limit(quota.Limit{Provider: "p", Window: "w", Used: new(0.5)}) // nobody watches
}
