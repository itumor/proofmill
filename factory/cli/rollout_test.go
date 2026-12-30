package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorRollout(t *testing.T) {
	t.Chdir(t.TempDir()) // the default data folder is relative
	if err := os.Mkdir("tickets", 0o700); err != nil {
		t.Fatal(err)
	}
	doctor := func(rollout string) (string, error) {
		t.Helper()
		if err := os.WriteFile("factory.yaml", []byte(text+rollout), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		was := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = was }()
		failed := run(t.Context(), []string{"doctor", "--offline"}, nil)
		said, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(said), failed
	}
	if said, err := doctor(""); err != nil || strings.Contains(strings.ToLower(said), "rollout") {
		t.Errorf("without the setting: %v\n%s", err, said)
	}
	said, err := doctor("  rollout: { steps: [{ share: 10 }, { share: 50 }, { share: 100 }] }\n")
	if err != nil || !strings.Contains(said, "\nrollout step 1: 10%\nrollout step 2: 50%\nrollout step 3: 100%\n") {
		t.Errorf("valid steps: %v\n%s", err, said)
	}
	said, err = doctor("  rollout: { steps: [{ share: 10 }, { share: 5 }] }\n")
	if err == nil || !strings.Contains(said, "\nPROBLEM: Rollout step 2 has a share of 5%") {
		t.Errorf("decreasing steps: %v\n%s", err, said)
	}
}
