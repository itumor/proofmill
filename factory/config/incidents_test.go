package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncidentsNeedsASource(t *testing.T) {
	load := func(incidents string) (*Config, error) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := strings.Replace(baseText, "features:\n", "features:\n  incidents: "+incidents+"\n", 1)
		if !strings.Contains(text, "incidents: "+incidents) {
			t.Fatal("the base text has no features")
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	for incidents, on := range map[string]bool{
		`{ on: true, source: "https://alerts.example.com/api/v2/alerts" }`: true,
		`{ source: "http://127.0.0.1:9093/api/v2/alerts?silenced=false" }`: false,
	} {
		c, err := load(incidents)
		if err != nil {
			t.Fatalf("%s: %v", incidents, err)
		}
		if c.Feature("incidents").On != on {
			t.Errorf("%s: on is not %v", incidents, on)
		}
	}
	for _, incidents := range []string{`{ on: true }`, `{ on: false }`, `{}`, `{ on: true, source: "" }`,
		`{ on: true, source: "alerts.example.com" }`, `{ on: true, source: "file:///etc/passwd" }`,
		`{ on: true, source: "https://me:secret@alerts.example.com" }`} {
		if _, err := load(incidents); err == nil || !strings.Contains(err.Error(), "source") {
			t.Errorf("%s: %v", incidents, err)
		}
	}
	if _, err := load(`{ on: true, source: "https://alerts.example.com", tickets: true }`); err == nil || !strings.Contains(err.Error(), "tickets") {
		t.Errorf("an unknown setting: %v", err)
	}
	if (&Config{}).Feature("incidents").On {
		t.Error("incidents is on without a setting")
	}
}
