package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

// Whoever reads only factory.yaml must learn that the panel changed something.
func TestDoctorNamesTheChangesOfThePanel(t *testing.T) {
	file, data := configured(t, modelled), t.TempDir()
	said := func() string {
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		c, err := config.Load(file, config.ChangesFile(data))
		if err != nil {
			t.Fatal(err)
		}
		was := os.Stdout
		os.Stdout = out
		doctor(t.Context(), c, data, true)
		os.Stdout = was
		b, _ := os.ReadFile(out.Name())
		return string(b)
	}
	if text := said(); strings.Contains(text, "come from the panel") {
		t.Error("control:", text)
	}
	os.WriteFile(config.ChangesFile(data), []byte("limits: { parallel: 7 }\n"), 0o600)
	if text := said(); !strings.Contains(text, "come from the panel and win over the config file: limits.parallel") || !strings.Contains(text, "remove "+config.ChangesFile(data)) {
		t.Error(text)
	}
	if text := said(); strings.Contains(text, "no limit is set") || strings.Contains(text, "every waiting job") {
		t.Error("control:", text)
	}
	os.WriteFile(config.ChangesFile(data), []byte("limits: { parallel: none, usd_per_day: none }\n"), 0o600)
	if text := said(); !strings.Contains(text, "no limit is set for: Jobs at the same time, US dollars for each day.") || !strings.Contains(text, "up to 4 CPUs and 4096 MB") {
		t.Error(text)
	}
}
