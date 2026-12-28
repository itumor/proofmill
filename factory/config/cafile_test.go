package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The certificate lies beside factory.yaml, no matter in which folder the factory was started.
func TestTheCertificateLiesBesideTheConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "factory.yaml")
	other := filepath.Join(dir, "elsewhere", "own.pem")
	text := `version: 1
connections:
  gl: {type: gitlab, url: "https://gitlab.example", ca_file: company.pem, token: "env:PROOFMILL_T"}
  jira: {type: jira, flavor: data-center, path: APP, token: "env:PROOFMILL_T", url: "https://jira.example", ca_file: "` + other + `"}
  gh: {type: github, token: "env:PROOFMILL_T"}
routes:
  - {from: {connection: jira}, to: {connection: gl, repos: [acme/app]}}
`
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	c, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"gl": filepath.Join(dir, "company.pem"), "jira": other, "gh": ""} {
		if got := c.Connections[name].CAFile; got != want {
			t.Errorf("%s: ca_file is %q, want %q", name, got, want)
		}
	}
}
