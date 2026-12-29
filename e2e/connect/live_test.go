package connect

import (
	"os"
	"testing"

	"github.com/itumor/proofmill/e2e/connect/stub"
)

// Real services. Set the variables of a row to test it. The test only reads: doctor asks once for the
// tickets and for the default branch. A full job is a second step, with a repo made for it.
var services = map[string]struct{ kind, flavor, url, token, path string }{
	"GitHub.com":               {"github", "", "", "PROOFMILL_GITHUB_TOKEN", "PROOFMILL_GITHUB_REPO"},
	"GitHub Enterprise Server": {"github", "", "PROOFMILL_GHES_URL", "PROOFMILL_GHES_TOKEN", "PROOFMILL_GHES_REPO"},
	"Jira Cloud":               {"jira", "cloud", "PROOFMILL_JIRA_CLOUD_URL", "PROOFMILL_JIRA_CLOUD_TOKEN", "PROOFMILL_JIRA_CLOUD_PROJECT"},
	"Jira Data Center":         {"jira", "data-center", "PROOFMILL_JIRA_DC_URL", "PROOFMILL_JIRA_DC_TOKEN", "PROOFMILL_JIRA_DC_PROJECT"},
	"Linear":                   {"linear", "", "", "PROOFMILL_LINEAR_TOKEN", "PROOFMILL_LINEAR_TEAM"},
}

func live(t *testing.T, name string, get func(string) string) {
	s := services[name]
	for _, v := range []string{s.url, s.token, s.path} {
		if v != "" && get(v) == "" {
			t.Skip("UNPROVEN: set", s.url, s.token, s.path)
		}
	}
	in := func() m {
		c := m{"type": s.kind, "path": get(s.path)}
		if s.flavor != "" {
			c["flavor"] = s.flavor
		}
		if s.url != "" {
			c["url"] = get(s.url)
		}
		return c
	}
	for token, good := range map[string]bool{get(s.token): true, "not-the-token": false} {
		out, outToken, repo := in(), token, get(s.path)
		if s.kind != "github" { // no forge: the requests would go to a stub
			g := stub.NewGitHub(t)
			g.Commit("acme/app", "main", code)
			out, outToken, repo = m{"type": "github", "url": g.URL}, g.Token, "acme/app"
		}
		f := newFactory(t, in(), out, token, outToken, m{"labels": []string{"factory"}}, []string{repo}, fix)
		if text, err := f.run(t, "doctor"); (err == nil) != good {
			t.Errorf("with the right token: %v, error: %v\n%s", good, err, text)
		}
	}
}

func TestLive(t *testing.T) {
	short(t)
	for name := range services {
		t.Run(name, func(t *testing.T) { live(t, name, os.Getenv) })
	}
}

// The same test on stubs, so that it works on the day when somebody sets a variable.
func TestLiveOnStubs(t *testing.T) {
	short(t)
	g := stub.NewGitHub(t)
	g.Commit("acme/app", "main", code)
	cloud, dc := stub.NewJira(t, true), stub.NewJira(t, false)
	set := map[string]string{
		"PROOFMILL_GHES_URL": g.URL, "PROOFMILL_GHES_TOKEN": g.Token, "PROOFMILL_GHES_REPO": "acme/app",
		"PROOFMILL_JIRA_CLOUD_URL": cloud.URL, "PROOFMILL_JIRA_CLOUD_TOKEN": cloud.Token, "PROOFMILL_JIRA_CLOUD_PROJECT": "KAN",
		"PROOFMILL_JIRA_DC_URL": dc.URL, "PROOFMILL_JIRA_DC_TOKEN": dc.Token, "PROOFMILL_JIRA_DC_PROJECT": "KAN",
	}
	for _, name := range []string{"GitHub Enterprise Server", "Jira Cloud", "Jira Data Center"} {
		t.Run(name, func(t *testing.T) { live(t, name, func(k string) string { return set[k] }) })
	}
}
