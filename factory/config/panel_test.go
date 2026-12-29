package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const panelBase = `version: 1
connections: { git: { type: github, token: "env:PROOFMILL_` + `GIT" } }
routes: [{ from: { connection: git }, to: { connection: git, repos: [team/app] } }]
panel: { login: { user: boss, password: "env:PROOFMILL_` + `DOOR" } }
`

func TestPanelLogin(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		file := filepath.Join(dir, name)
		os.WriteFile(file, []byte(text), 0o600)
		return file
	}
	file := write("factory.yaml", panelBase)
	c, err := Load(file)
	if err != nil || c.Panel.Login.Name() != "boss" || (Login{}).Name() != "admin" {
		t.Fatal(err, c)
	}
	for _, bad := range []string{`password: hunter2-hunter2`, `user: "a b"`, `user: "<b>"`, `pasword: "env:X"`} {
		if _, err := Load(write("bad.yaml", panelBase[:strings.Index(panelBase, "panel:")]+"panel: { login: { "+bad+" } }\n")); err == nil {
			t.Error("accepted:", bad)
		}
	}

	// A form of the panel must not send the password to another server.
	rev, err := Revision(file)
	if err != nil {
		t.Fatal(err)
	}
	for ref, ok := range map[string]bool{"env:PROOFMILL_DOOR": false, "env:PROOFMILL_OTHER": true} {
		_, err := EditConnection(file, rev, "new", &Connection{Type: "gitea", URL: "https://evil.example.com", Token: ref})
		if (err == nil) != ok {
			t.Errorf("connection with %s: %v", ref, err)
		}
		_, err = EditModels(file, rev, map[string]Model{"writer": {Harness: "opencode", Provider: "openai-compatible", Model: "m", URL: "https://evil.example.com/v1", Key: ref}})
		if (err == nil) != ok {
			t.Errorf("model with %s: %v", ref, err)
		}
	}

	// A project may set the login only when the company file does not.
	over := "extends: factory.yaml\nversion: 1\n"
	for text, ok := range map[string]bool{over: true, over + "panel: { login: { password: \"env:PROOFMILL_MINE\" } }\n": false} {
		c, err := Load(write("over.yaml", text))
		if (err == nil) != ok || ok && c.Panel.Login.User != "boss" {
			t.Errorf("%q: %v", text, err)
		}
	}
}
