package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkerQuietMinutes(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Limit("worker_quiet_minutes") != 0 || c.WorkerLimits().QuietS != 0 {
		t.Error("it is on by default:", c.Limit("worker_quiet_minutes"))
	}
	for text, ok := range map[string]bool{"0": true, "5": true, "480": true, "481": false, "-1": false, "1.5": false, "none": false} {
		if _, err := load(t, good+"limits: { worker_quiet_minutes: "+text+" }\n"); (err == nil) != ok {
			t.Error(text, err)
		}
	}
	c.Limits = Limits{"worker_quiet_minutes": 5}
	w := c.WorkerLimits()
	if w.QuietS != 300 {
		t.Error(w.QuietS)
	}
	// The contract of external sandbox programs refuses a limit that it does not know.
	if b, err := json.Marshal(w); err != nil || strings.Contains(strings.ToLower(string(b)), "quiet") {
		t.Errorf("%s %v", b, err)
	}
}
