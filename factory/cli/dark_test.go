package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// A file that somebody edits by hand asks for the dark and does not get it, and every command that reads the
// settings anew, as after a restart, comes to the same answer.
func TestTheDarkOnTheCommandLine(t *testing.T) {
	const low = "First try: 9 of 20 tickets, the target is 10."
	open := []string{low}
	old := autonomy.OpenConditions
	autonomy.OpenConditions = func(*config.Config, int, []audit.Record, time.Time) []string { return open }
	t.Cleanup(func() { autonomy.OpenConditions = old })
	file, data := configured(t, strings.Replace(sound, "  - from:", "  - name: Shop\n    mode: dark\n    auto_mode: true\n    from:", 1)), filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) error {
		return run(t.Context(), append([]string{"--config", file, "--data", data}, args...), nil)
	}
	dark := func() bool {
		t.Helper()
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := newest(audit.File(data))()
		if err != nil {
			t.Fatal(err)
		}
		autonomy.Darken(c, recs, time.Now())
		return c.Routes[0].MayMerge() == 2
	}
	doctor := func(want string) {
		t.Helper()
		text, err := examined(t, file, data)
		if said := strings.Contains(text, "asks for mode: dark"); said != (want != "") || said != (err != nil) || !strings.Contains(text, want) {
			t.Errorf("doctor does not say %q: %v\n%s", want, err, text)
		}
	}
	doctor("Route 1 asks for mode: dark, but a person merges, because no admin has turned it on yet. Open now: " + low)
	if err := command("--role", "admin", "dark-on", "Shop"); err == nil || !strings.Contains(err.Error(), low) || dark() {
		t.Error("an open condition:", err)
	}
	open = nil
	doctor("Every condition is met now")
	if err := command("dark-on", "Shop"); err == nil || !strings.Contains(err.Error(), "refused") || dark() {
		t.Error("an operator:", err)
	}
	if err := command("--role", "admin", "dark-on", "Shoe"); err == nil || !strings.Contains(err.Error(), "only: Shop") {
		t.Error("another name:", err)
	}
	if err := command("--role", "admin", "dark-on", "shop"); err != nil || !dark() {
		t.Error("an admin:", err)
	}
	doctor("")
	open = []string{low}
	if dark() {
		t.Error("it merges with a number below its target")
	}
	doctor(low)
	os.WriteFile(file, []byte(strings.Replace(sound, "  - from:", "  - name: Shop\n    from:", 1)), 0o600)
	if err := command("--role", "admin", "dark-on", "Shop"); err == nil || !strings.Contains(err.Error(), "mode: dark") {
		t.Error("a project that does not ask for it:", err)
	}
}
