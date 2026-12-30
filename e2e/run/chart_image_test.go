package run

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The name of the Secret for a private registry reaches the pods of the chart and the sandboxes.
func TestChartPullSecret(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("helm", "template", "factory", "../../deploy/helm/proofmill", "--set", "config.version=1,pullSecret=registry-login")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, want := range []string{"pull_secret: registry-login", `imagePullSecrets: [{ name: "registry-login" }]`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

// The router, the panel and the proxies run the same image: the name and the version of the values, or a
// full name as it is. It needs no cluster for this.
func TestChartImage(t *testing.T) {
	t.Parallel()
	const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	images := regexp.MustCompile(`(?m)^\s*(?:- )?(image|proxy_image): "?([^"\s]+)"?\s*$`)
	for name, c := range map[string]struct {
		set  []string
		want string
	}{
		"no setting":              {nil, "proofmill:latest"},
		"a version":               {[]string{"version=0.1.0"}, "proofmill:0.1.0"},
		"a name and a version":    {[]string{"image=registry.example.com/proofmill", "version=0.1.0"}, "registry.example.com/proofmill:0.1.0"},
		"a name alone":            {[]string{"image=registry.example.com/proofmill"}, "registry.example.com/proofmill:latest"},
		"a port is no tag":        {[]string{"image=registry.example.com:5000/proofmill", "version=0.1.0"}, "registry.example.com:5000/proofmill:0.1.0"},
		"a full name":             {[]string{"image=registry.example.com/proofmill:2", "version=0.1.0"}, "registry.example.com/proofmill:2"},
		"a full name with a port": {[]string{"image=registry.example.com:5000/proofmill:2", "version=0.1.0"}, "registry.example.com:5000/proofmill:2"},
		"a digest":                {[]string{"image=registry.example.com/proofmill" + digest, "version=0.1.0"}, "registry.example.com/proofmill" + digest},
	} {
		args := []string{"template", "factory", "../../deploy/helm/proofmill", "--set", "config.version=1,panel.enabled=true,panel.url=https://factory.example.com,config.panel.login.password=env:PROOFMILL_PANEL_PASSWORD"}
		for _, x := range c.set {
			args = append(args, "--set-string", x)
		}
		cmd := exec.Command("helm", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v %s", name, err, out)
			continue
		}
		seen := map[string]int{}
		for _, m := range images.FindAllStringSubmatch(string(out), -1) {
			seen[m[1]]++
			if m[2] != c.want {
				t.Errorf("%s: %s is %s, want %s", name, m[1], m[2], c.want)
			}
		}
		if seen["image"] != 2 || seen["proxy_image"] != 1 { // the router and the panel, and the proxies
			t.Errorf("%s: found %v in %s", name, seen, out)
		}
	}
}
