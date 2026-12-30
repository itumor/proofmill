package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScaleParallelInAFile(t *testing.T) {
	load := func(limits string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := strings.Replace(baseText, "limits: { open_requests: 3 }", "limits: { "+limits+" }", 1)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	for limits, on := range map[string]bool{"parallel: 2": false, "scale_parallel: false": false, "scale_parallel: true, usd_per_job: 0.5": true} {
		c, err := load(limits)
		if err != nil {
			t.Fatal(limits, err)
		}
		if c.ScaleParallel() != on {
			t.Errorf("%s: %v", limits, c.Limits)
		}
	}
	for _, limits := range []string{"scale_parallel: 1", "scale_parallel: none", "scale_parallel: null", "parallel: true", "usd_per_job: 0", "usd_per_job: -1", "usd_per_job: none", "usd_per_job: true"} {
		if _, err := load(limits); err == nil {
			t.Error("accepted:", limits)
		}
	}
}

func TestScaleParallelStaysABoolean(t *testing.T) {
	const text = `{"parallel":"none","scale_parallel":true,"usd_per_job":10}`
	var l Limits
	if err := json.Unmarshal([]byte(text), &l); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(l); err != nil || string(b) != text {
		t.Errorf("%s %v", b, err)
	}
	if err := json.Unmarshal([]byte(`{"scale_parallel":1}`), &l); err == nil {
		t.Error("a number is no switch")
	}
}

func TestAnOverlayOnlyScalesDown(t *testing.T) {
	for _, x := range []struct{ base, ours, wrong string }{
		{"parallel: 4", "scale_parallel: true, usd_per_job: 10", ""},
		{"parallel: 4", "scale_parallel: false", ""},
		{"scale_parallel: false", "scale_parallel: true", ""},
		{"scale_parallel: true", "scale_parallel: true, usd_per_job: 1", ""},
		{"scale_parallel: true, usd_per_job: 10", "usd_per_job: 12", ""},
		{"scale_parallel: true, usd_per_job: 10", "parallel: 2", ""},
		{"scale_parallel: true, usd_per_job: 10", "scale_parallel: false", "limits.scale_parallel is on in the base"},
		{"usd_per_job: 10", "usd_per_job: 9", "limits.usd_per_job is 10 in the base and can only go up"},
	} {
		base := strings.Replace(baseText, "open_requests: 3", x.base, 1)
		c, _, err := loadOverlay(t, base, "limits: { "+x.ours+" }\n")
		if x.wrong != "" {
			if err == nil || !strings.Contains(err.Error(), x.wrong) {
				t.Errorf("%s over %s: %v", x.ours, x.base, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s over %s: %v", x.ours, x.base, err)
		} else if on := strings.Contains(x.base+x.ours, "scale_parallel: true"); c.ScaleParallel() != on {
			t.Errorf("%s over %s: %v", x.ours, x.base, c.Limits)
		}
	}
}
