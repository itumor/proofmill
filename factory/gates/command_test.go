package gates

import (
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
)

// The table of roles holds on the command line too, as a help against mistakes.
func TestCommandsAskForTheRole(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}}
	for name, args := range map[string][]string{"reverted": {"J-1"}, "autonomy": nil} {
		for role, refused := range map[string]bool{"viewer": true, "approver": true, "operator": false, "admin": false} {
			err := command.All[name].Run(t.Context(), command.Env{Config: c, Data: t.TempDir(), Actor: "x", Role: role}, args)
			if got := err != nil && strings.Contains(err.Error(), "refused: role "+role); got != refused {
				t.Errorf("%s as %s: %v", name, role, err)
			}
		}
	}
}

// "autonomy --dry-run" must not merge.
func TestAutonomyRefusesWhatItDoesNotKnow(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}}
	for _, name := range []string{"autonomy", "audit-otlp"} {
		err := command.All[name].Run(t.Context(), command.Env{Config: c, Data: t.TempDir(), Actor: "x", Role: "operator"}, []string{"--dry-run"})
		if err == nil || !strings.Contains(err.Error(), `does not know "--dry-run"`) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
