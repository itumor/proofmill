package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
)

// examined runs doctor and returns what it prints.
func examined(t *testing.T, file, data string) (string, error) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	bad := run(t.Context(), []string{"--config", file, "--data", data, "--offline", "doctor"}, nil)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), bad
}

func TestDoctorSaysWhetherTheBreakerWouldTrip(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	with := func(block string) string {
		return configured(t, strings.Replace(sound, "features:\n", "features:\n"+block, 1))
	}
	const low = "  breaker: { on: false, window_minutes: 30, failed_jobs: 1, broken_mains: 2 }\n"
	expect := func(block string, yet bool, lines ...string) {
		t.Helper()
		text, err := examined(t, with(block), data)
		if err != nil {
			t.Errorf("%q changes the exit code: %v", block, err)
		}
		for _, l := range lines {
			if !strings.Contains(text, "\n"+l+"\n") {
				t.Errorf("%q: no line %q in\n%s", block, l, text)
			}
		}
		if strings.Contains(text, "The breaker does not stop the factory yet") != yet {
			t.Errorf("%q: the note is wrong in\n%s", block, text)
		}
	}
	expect(low, false, "breaker: failed_jobs 0 of 1 in 30 minutes, would not trip", "breaker: broken_mains 0 of 2 in 30 minutes, would not trip")
	if _, err := os.Stat(data); err == nil {
		t.Error("doctor made a data folder")
	}
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		action string
		detail any
	}{{"job.failed", nil}, {"autonomy.main", map[string]string{"repo": "a/two", "ci": "failed"}}} {
		if _, err := log.Append("test", r.action, "T-1", r.detail); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.ReadFile(audit.File(data))
	expect(low, false, "breaker: failed_jobs 1 of 1 in 30 minutes, would trip", "breaker: broken_mains 1 of 2 in 30 minutes, would not trip")
	expect(strings.Replace(low, "false", "true", 1), true, "breaker: failed_jobs 1 of 1 in 30 minutes, would trip")
	expect("", false, "breaker: failed_jobs 1 of 5 in 60 minutes, would not trip", "breaker: broken_mains 1 of 2 in 60 minutes, would not trip")
	after, _ := os.ReadFile(audit.File(data))
	if files, _ := os.ReadDir(data); len(files) != 1 || string(after) != string(before) {
		t.Errorf("doctor changed the data folder: %v", files)
	}
}

func TestBreakerRefusesAnUnknownKey(t *testing.T) {
	for block, want := range map[string]string{
		"{ on: false, failed_jobs: 3 }":              "",
		"{ on: false, failed_jobz: 3 }":              "failed_jobz",
		"{ on: true, provider: \"exec:./breaker\" }": "provider",
		"{ failed_jobs: 3 }":                         "on",
		"{ on: true, failed_jobs: 0 }":               "failed_jobs",
		"{ on: true, broken_mains: 1.5 }":            "broken_mains",
	} {
		_, err := examined(t, configured(t, strings.Replace(sound, "features:\n", "features:\n  breaker: "+block+"\n", 1)), t.TempDir())
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", block, err)
		}
	}
}
