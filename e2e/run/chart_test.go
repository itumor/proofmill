package run

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The chart starts the panel only with a login: a password in a Secret, or a policy file. It needs no
// cluster for this.
func TestChartPanelLogin(t *testing.T) {
	t.Parallel()
	const password = "config.panel.login.password="
	for name, c := range map[string]struct {
		set  []string
		want string
		ok   bool
	}{
		"no login":           {nil, "the panel needs a login", false},
		"a literal password": {[]string{password + "hunter2-hunter2"}, "config.panel.login.password must name a variable", false},
		"a password":         {[]string{password + "env:PROOFMILL_PANEL_PASSWORD"}, "password: env:PROOFMILL_PANEL_PASSWORD", true},
		"a policy file":      {[]string{"config.features.gates.policy=/policy/policy.yaml"}, "policy: /policy/policy.yaml", true},
	} {
		args := []string{"template", "factory", "../../deploy/helm/proofmill", "--set", "config.version=1,panel.enabled=true,panel.url=https://factory.example.com"}
		for _, x := range c.set {
			args = append(args, "--set", x)
		}
		cmd := exec.Command("helm", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		if text := string(out); (err == nil) != c.ok || !strings.Contains(text, c.want) || strings.Contains(text, "name: factory-panel") != c.ok || strings.Contains(text, "hunter2") {
			t.Errorf("%s: %v %s", name, err, text)
		}
	}
}
