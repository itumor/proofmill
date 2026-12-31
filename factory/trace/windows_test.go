package trace

import (
	"fmt"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/quota"
)

func TestEveryLimitOfOneEventIsKept(t *testing.T) {
	data := t.TempDir()
	ctx, _, _ := watched(t, data, 0)
	w := Begin(ctx, "writer")
	five, seven := time.Now().Add(time.Hour).Unix(), time.Now().Add(100*time.Hour).Unix()
	fmt.Fprintf(w, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":%d,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":%d},"seven_day":{"utilization":0.04,"resetsAt":%d}}}}`+"\n", five, five, seven)
	got, err := quota.Newest(data, time.Now())
	if err != nil || len(got) != 2 {
		t.Fatal(err, got)
	}
	for _, l := range got {
		percent, reset := 8, five
		if l.Window == quota.Week {
			percent, reset = 4, seven
		}
		if l.Provider != quota.Claude || l.Percent() != percent || l.Reset.Unix() != reset {
			t.Errorf("%+v", l)
		}
	}
	if got[0].Window == got[1].Window {
		t.Error("one window twice", got)
	}
}
