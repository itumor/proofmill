package cli

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

// The program has every part that auto_mode turns on, so the switch can be used.
func TestAutoModeIsInThisVersion(t *testing.T) {
	for _, part := range []string{"resolve_conflicts", "auto_now"} {
		if !config.Can[part] {
			t.Errorf("%s is missing, so nobody can turn auto_mode on", part)
		}
	}
}
