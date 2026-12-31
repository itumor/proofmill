package cli

import (
	"strings"
	"testing"
)

func TestDoctorRefusesEffortForOpenCode(t *testing.T) {
	for _, x := range []struct{ harness, effort, want string }{
		{"opencode", ", effort: high", "opencode takes no effort"},
		{"opencode", "", ""},
		{"codex", ", effort: ultra", ""},
	} {
		text := strings.Replace(sound, "  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }\n", "  sandbox: { on: true, provider: docker }\n  review_agent: { on: false }\n  model_choice: { on: true, prices: { m: { input: 1, output: 1 } } }\n", 1) +
			"models:\n  writer: { harness: " + x.harness + ", provider: openai, model: m, key: \"env:PROOFMILL_TEST_FORGE\"" + x.effort + " }\n"
		got := strings.Join(problems(t.Context(), loaded(t, configured(t, text)), t.TempDir(), true), "\n")
		if (got == "") != (x.want == "") || !strings.Contains(got, x.want) {
			t.Errorf("%+v: %q", x, got)
		}
	}
}

func TestTheLogNamesTheEffort(t *testing.T) {
	text := sound + "models:\n  writer: { harness: codex, provider: openai, model: m, effort: high }\n"
	if got := shownText(loaded(t, configured(t, text)))["models"]; got != `{"writer":"codex openai/m, effort high"}` {
		t.Error(got)
	}
}
