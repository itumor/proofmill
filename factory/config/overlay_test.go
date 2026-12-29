package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const baseText = `version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "file:secrets/token" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/b] }
    pack: [python, ./packs/base]
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
  deeper_checks: { on: true, provider: [builtin, "exec:sh ./check.sh"], level: strict }
  request: { on: true }
  memory: { on: false }
limits: { open_requests: 3 }
extra_protected_classes: [billing]
`

func loadOverlay(t *testing.T, base, text string) (*Config, string, error) {
	t.Helper()
	return loadOverlayIn(t, t.TempDir(), base, text)
}

func loadOverlayIn(t *testing.T, dir, base, text string) (*Config, string, error) {
	t.Helper()
	for name, body := range map[string]string{"base/factory.yaml": base, "company/factory.yaml": "version: 1\nextends: ../base/factory.yaml\n" + text} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Load(filepath.Join(dir, "company", "factory.yaml"))
	return c, dir, err
}

func TestAnOverlayAddsAndTightens(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "gates": {"builtin", "exec"}, "audit": {"builtin"},
		"deeper_checks": {"builtin", "exec"}, "request": {"builtin"}, "memory": {"builtin"}}
	t.Cleanup(func() { Built = was })
	c, dir, err := loadOverlay(t, baseText, `
connections:
  board: { type: file, path: ./board }
routes:
  - from: { connection: board }
    to: { connection: forge, repos: [a/own] }
    pack: [./packs/own]
features:
  deeper_checks: { on: true, provider: [builtin, "exec:sh ../base/check.sh", "exec:./own"] }
  gates: { on: true, provider: "exec:./policy", env: { KEY: "env:X" } }
  memory: { on: true, repo: a/lessons }
limits: { open_requests: 2, usd_per_day: 1 }
extra_protected_classes: [customer_data]
`)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Problems(); len(p) != 0 {
		t.Error(p)
	}
	if c.Dir != filepath.Join(dir, "company") || c.Connections["tickets"].Path != filepath.Join(dir, "base/tickets") || c.Connections["board"].Path != "./board" {
		t.Errorf("paths: %s %+v", c.Dir, c.Connections)
	}
	if c.Connections["forge"].Token != "file:"+filepath.Join(dir, "base/secrets/token") {
		t.Errorf("the secret of the base moved: %+v", c.Connections["forge"])
	}
	if len(c.Routes) != 2 || c.Routes[0].Pack[1] != filepath.Join(dir, "base/packs/base") || c.Routes[1].Pack[0] != "./packs/own" {
		t.Errorf("%+v", c.Routes)
	}
	if c.Limit("open_requests") != 2 || c.Limit("usd_per_day") != 1 || c.Limit("parallel") != 4 {
		t.Errorf("%v", c.Limits)
	}
	d := c.Feature("deeper_checks")
	if len(d.Names()) != 3 || d.Names()[1] != "exec:sh "+filepath.Join(dir, "base/check.sh") || d.Settings["level"] != "strict" || !c.Feature("memory").On {
		t.Errorf("%+v", c.Features)
	}
	for _, class := range []string{"secrets", "billing", "customer_data"} {
		if !slices.Contains(c.Protected(), class) || c.Routes[1].Level(class, c.Protected()) != "propose" {
			t.Errorf("%s is not protected", class)
		}
	}
}

func TestAnOverlayCannotWeaken(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "gates": {"builtin"}, "audit": {"builtin"}, "tests": {"builtin"},
		"deeper_checks": {"builtin", "exec"}, "request": {"builtin"}}
	t.Cleanup(func() { Built = was })
	const route = "routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [c/d] }, "
	for name, c := range map[string]struct{ text, want string }{
		"protected list replaced":     {"protected_classes: [secrets]", "protected_classes"},
		"protected class removed":     {"extra_protected_classes: ['-secrets']", "only adds classes"},
		"protected list no list":      {"extra_protected_classes: none", "must be a list"},
		"feature off":                 {"features: { request: { on: false } }", "cannot be switched off"},
		"default feature off":         {"features: { tests: { on: false } }", "cannot be switched off"},
		"gates off":                   {"features: { gates: { on: false } }", "cannot be switched off"},
		"provider dropped":            {"features: { deeper_checks: { on: true, provider: builtin } }", "must keep the provider"},
		"default provider replaced":   {"features: { tests: { on: true, provider: 'exec:true' } }", "must keep the provider builtin"},
		"sandbox replaced":            {"features: { sandbox: { on: true, provider: 'exec:./none' } }", "must keep the provider docker"},
		"setting changed":             {"features: { deeper_checks: { on: true, level: lax } }", "level is set in the base"},
		"guard tuned":                 {"features: { tests: { on: true, restore_paths: [] } }", "cannot tune"},
		"env of a base program":       {"features: { deeper_checks: { on: true, env: { MODE: 'env:X' } } }", "would reach a program of the base"},
		"unset setting of the base":   {"features: { request: { on: true, settle_minutes: 0 } }", "cannot tune"},
		"limit up":                    {"limits: { open_requests: 4 }", "can only go down"},
		"no limit":                    {"limits: { open_requests: none }", "limits.open_requests is 3"},
		"no limit over a default":     {"limits: { usd_per_run: none }", "limits.usd_per_run is 5"},
		"default worker size up":      {"limits: { worker_memory_mb: 4096 }", "can only go down"},
		"default limit up":            {"limits: { usd_per_run: 5.01 }", "can only go down"},
		"more tries than the default": {route + "recover: 4 }]", "limits.repair_rounds of the base allows 3"},
		"connection redefined":        {"connections: { forge: { type: gitea, url: 'http://evil.example', token: 'env:X' } }", "connections.forge is defined"},
		"second route to a base repo": {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [A/b/] }, autonomy: propose }]", "plain name"},
		"base repo with .git":         {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [a/b.git] } }]", "plain name"},
		"base repo, double slash":     {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [a//b] } }]", "plain name"},
		"base repo, escaped":          {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: ['a%2Fb'] } }]", "plain name"},
		"base repo, dot":              {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [./a/b] } }]", "plain name"},
		"base repo, hidden letter":    {`routes: [{ from: { connection: tickets }, to: { connection: forge, repos: ["a/b\u200b"] } }]`, "plain name"},
		"base repo, line end":         {`routes: [{ from: { connection: tickets }, to: { connection: forge, repos: ["a/b\n"] } }]`, "plain name"},
		"base repo by number":         {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: ['12'] } }]", "plain name"},
		"base repo, other case":       {"routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [A/B] } }]", "already has a route to a/b"},
		"limit without end":           {"limits: { open_requests: .inf }", "limits.open_requests is 3"},
		"default of a port replaced":  {"features: { request: { on: true, provider: 'exec:./own' } }", "must keep the provider builtin"},
		"routes no list":              {"routes: none", "must be a list"},
		"features no block":           {"features: [gates]", "must be a block"},
		"other version":               {"", "version differs"},
		"unknown key":                 {"allow_everything: true", "allow_everything"},
	} {
		t.Run(name, func(t *testing.T) {
			base := baseText
			if name == "other version" {
				base = strings.Replace(base, "version: 1", "version: 2", 1)
			}
			if _, _, err := loadOverlay(t, base, c.text); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
	// A protected class cannot rise, whether the base or the overlay protects it.
	for _, class := range []string{"secrets", "billing", "customer_data"} {
		c, _, err := loadOverlay(t, baseText, `routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [a/own] }, autonomy: { default: propose, `+class+`: auto } }]
extra_protected_classes: [customer_data]`)
		if err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(c.Problems(), " "); !strings.Contains(p, "always stays at propose") || c.Routes[1].Level(class, c.Protected()) != "propose" {
			t.Errorf("%s: %s", class, p)
		}
	}
	if _, _, err := loadOverlay(t, "version: 1\nextends: x.yaml\n", ""); err == nil || !strings.Contains(err.Error(), "only one level") {
		t.Error(err)
	}
	if _, err := load(t, "version: 1\nextends: https://example.com/factory.yaml\n"); err == nil || !strings.Contains(err.Error(), "path of a file") {
		t.Error(err)
	}
}

func TestTheProjectOfATrackerIsNoFolder(t *testing.T) {
	dir := t.TempDir()
	got := absolute(map[string]any{
		"code":    map[string]any{"type": "github", "path": "team/app"},
		"tickets": map[string]any{"type": "file", "path": "tickets"},
	}, dir, dir, "connections").(map[string]any)
	if p := got["code"].(map[string]any)["path"]; p != "team/app" {
		t.Error(p)
	}
	if p := got["tickets"].(map[string]any)["path"]; p != filepath.Join(dir, "tickets") {
		t.Error(p)
	}
}

func TestAnOverlayEngineGetsNoSecretOfTheBase(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "deeper_checks": {"builtin", "exec"}, "request": {"builtin"}, "memory": {"builtin"}}
	engines := Engines
	Engines = []string{"builtin", "exec"}
	t.Cleanup(func() { Built, Engines = was, engines })
	over := `
connections:
  board: { type: file, path: ./board }
routes:
  - from: { connection: board }
    to: { connection: forge, repos: [a/own] }
    engine: "exec:./own"
`
	withEnv := strings.Replace(baseText, "command: [sh, work.sh]", `command: [sh, work.sh], engine: { env: { OTHER_TOKEN: "env:PROOFMILL_X" } }`, 1)
	_, _, err := loadOverlay(t, withEnv, over)
	if err == nil || !strings.Contains(err.Error(), "the engine exec:./own of a route would get sandbox.engine.env of the base") {
		t.Errorf("got %v", err)
	}
	if _, _, err := loadOverlay(t, baseText, over); err != nil {
		t.Error(err)
	}

	// Already refused: an env for the overlay's own engine, and another one for engines of the base.
	own := over + `features: { sandbox: { engine: { env: { OWN: "env:PROOFMILL_Y" } } } }`
	if _, _, err := loadOverlay(t, baseText, own); err == nil || !strings.Contains(err.Error(), "cannot tune") {
		t.Errorf("own env: got %v", err)
	}
	baseEngine := strings.Replace(baseText, "    pack: [python, ./packs/base]", "    pack: [python]\n    engine: \"exec:./theirs\"", 1)
	if _, _, err := loadOverlay(t, baseEngine, own); err == nil || !strings.Contains(err.Error(), "cannot tune") {
		t.Errorf("env of a base engine added: got %v", err)
	}
	baseEngine = strings.Replace(baseEngine, "command: [sh, work.sh]", `command: [sh, work.sh], engine: { env: { OTHER_TOKEN: "env:PROOFMILL_X" } }`, 1)
	if _, _, err := loadOverlay(t, baseEngine, own); err == nil || !strings.Contains(err.Error(), "sandbox.engine is set in the base") {
		t.Errorf("env of a base engine changed: got %v", err)
	}
}

func TestAProgramOfTheOverlayGetsNoSecretOfTheBase(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "deeper_checks": {"builtin", "exec"}, "request": {"builtin"}, "memory": {"builtin", "exec"}}
	t.Cleanup(func() { Built = was })
	for _, on := range []string{"true", "false"} {
		env := strings.Replace(baseText, "memory: { on: false }", "memory: { on: "+on+`, provider: builtin, repo: a/lessons, env: { KEY: "env:PROOFMILL_X" } }`, 1)
		over := `features: { deeper_checks: { on: true, provider: [builtin, "exec:sh ../base/check.sh", "exec:./own"] }, memory: { on: true, provider: "exec:./mine" } }`
		if _, _, err := loadOverlay(t, env, over); err == nil || !strings.Contains(err.Error(), "features.memory.env of the base would reach exec:") {
			t.Errorf("on: %s: got %v", on, err)
		}
	}
	// Control: without a secret in the base the same program is fine.
	if _, _, err := loadOverlay(t, baseText, `features: { memory: { on: true, provider: "exec:./mine" } }`); err != nil {
		t.Error(err)
	}
}

// A command is cut at spaces, so a folder with a space in its name must not get into it.
func TestAnOverlayInAFolderWithASpace(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "gates": {"builtin", "exec"}, "deeper_checks": {"builtin", "exec"},
		"request": {"builtin"}, "memory": {"builtin"}}
	t.Cleanup(func() { Built = was })
	c, _, err := loadOverlayIn(t, filepath.Join(t.TempDir(), "my repos"), baseText, `
features:
  deeper_checks: { on: true, provider: [builtin, "exec:sh ../base/check.sh", "exec:./own"] }
  gates: { on: true, provider: "exec:python3 ./policy/x.py" }
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Feature("gates").Names(); !slices.Equal(got, []string{"exec:python3 ./policy/x.py"}) {
		t.Errorf("own command: %q", got)
	}
	if got := c.Feature("deeper_checks").Names(); !slices.Equal(got, []string{"builtin", "exec:sh ../base/check.sh", "exec:./own"}) {
		t.Errorf("command of the base: %q", got)
	}
}

// A secret of the base is for the server and the program that the base names. An overlay that reuses
// the reference would send it somewhere else.
func TestAnOverlayCannotSendTheSecretsOfTheBase(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "deeper_checks": {"builtin", "exec"}, "request": {"builtin"}, "memory": {"builtin"}}
	t.Cleanup(func() { Built = was })
	base := strings.Replace(baseText, "limits:", "models:\n  writer: { harness: claude-code, provider: anthropic, model: m, key: \"exec:security read key\" }\nlimits:", 1)
	i := strings.Index(base, `token: "`) + len(`token: "`)
	base = base[:i] + "env:BASE_TOKEN" + base[i+strings.Index(base[i:], `"`):]
	checks := `features: { deeper_checks: { on: true, provider: [builtin, "exec:sh ../base/check.sh", "exec:./own"], env: { T: "%s" } } }`
	for name, over := range map[string]string{
		"connection":        `connections: { other: { type: gitea, url: "http://127.0.0.1:2", token: "env:BASE_TOKEN" } }`,
		"model":             `models: { mine: { harness: claude-code, provider: anthropic, model: m, key: "env:BASE_TOKEN" } }`,
		"command as a key":  `models: { mine: { harness: claude-code, provider: anthropic, model: m, key: "exec:security  read key" } }`,
		"printed by a tool": `connections: { other: { type: gitea, url: "http://127.0.0.1:2", token: "exec:printenv BASE_TOKEN" } }`,
	} {
		if _, _, err := loadOverlay(t, base, over); err == nil || !strings.Contains(err.Error(), "uses a secret of the base") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	noExec := strings.Replace(base, `[builtin, "exec:sh ./check.sh"]`, "[builtin]", 1)
	own := strings.Replace(checks, `"exec:sh ../base/check.sh", `, "", 1)
	if _, _, err := loadOverlay(t, noExec, strings.Replace(own, "%s", "env:BASE_TOKEN", 1)); err == nil || !strings.Contains(err.Error(), "uses a secret of the base") {
		t.Error("a program of the overlay:", err)
	}
	// Controls: a secret of its own, and a repeated line of the base.
	for name, over := range map[string]string{
		"own":      strings.Replace(own, "%s", "env:BASE_TOKEN_2", 1),
		"repeated": `connections: { forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:BASE_TOKEN" } }`,
	} {
		if _, _, err := loadOverlay(t, noExec, over); err != nil && strings.Contains(err.Error(), "uses a secret of the base") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// One file has many names. A link, other letters or a program that prints it are still the same secret.
func TestAnOverlayCannotNameASecretFileInAnotherWay(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "deeper_checks": {"builtin", "exec"}, "request": {"builtin"}, "memory": {"builtin"}}
	t.Cleanup(func() { Built = was })
	i := strings.Index(baseText, `token: "`) + len(`token: "`)
	base := baseText[:i] + "file:./secret.txt" + baseText[i+strings.Index(baseText[i:], `"`):]
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "base"), 0o700)
	os.MkdirAll(filepath.Join(dir, "company"), 0o700)
	os.WriteFile(filepath.Join(dir, "base", "secret.txt"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "company", "own.txt"), []byte("y"), 0o600)
	if err := os.Symlink("../base/secret.txt", filepath.Join(dir, "company", "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "base", "secret.txt"), filepath.Join(dir, "company", "hard.txt")); err != nil {
		t.Fatal(err)
	}
	for ref, bad := range map[string]bool{"file:../base/secret.txt": true, "file:./link.txt": true, "file:hard.txt": true, "exec:cat ../base/secret.txt": true,
		"exec:cat link.txt": true, "file:./own.txt": false, "exec:cat own.txt": false} {
		_, _, err := loadOverlayIn(t, dir, base, `connections: { other: { type: gitea, url: "http://127.0.0.1:2", token: "`+ref+`" } }`)
		if got := err != nil && strings.Contains(err.Error(), "uses a secret of the base"); got != bad || !bad && err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
}

// A company that allows one try, or none, has to get that in every route of an overlay.
func TestAnOverlayMayTryLessOften(t *testing.T) {
	const route = "routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [c/d] }, recover: "
	base := strings.Replace(baseText, "open_requests: 3", "open_requests: 3, repair_rounds: 1", 1)
	if base == baseText {
		t.Fatal("the base has no limits to add to")
	}
	for text, want := range map[string]int{route + "0 }]": 0, route + "1 }]": 1, route + "2 }]": -1, "limits: { repair_rounds: 0 }": 0, "": 1} {
		c, _, err := loadOverlay(t, base, text)
		if want < 0 {
			if err == nil || !strings.Contains(err.Error(), "repair_rounds of the base allows 1") {
				t.Errorf("%s: %v", text, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", text, err)
		} else if n := c.Tries(c.Routes[len(c.Routes)-1]); n != want {
			t.Errorf("%s: %d tries, want %d", text, n, want)
		}
	}
}

// The base has no limit for the open requests. Its number of tries still counts for every route.
func TestTriesBelowABaseWithoutLimits(t *testing.T) {
	const route = "routes: [{ from: { connection: tickets }, to: { connection: forge, repos: [c/d] }, recover: "
	base := func(limits string) string {
		text := strings.Replace(baseText, "limits: { open_requests: 3 }", "limits: { "+limits+" }", 1)
		if text == baseText {
			t.Fatal("the base has other limits now")
		}
		return text
	}
	free := base("open_requests: none, repair_rounds: 1")
	c, _, err := loadOverlay(t, free, "limits: { open_requests: 500 }\n"+route+"1 }]")
	if err != nil || c.Limit("open_requests") != 500 || c.Tries(c.Routes[len(c.Routes)-1]) != 1 {
		t.Error("below no limit every number is tighter:", err)
	}
	if _, _, err := loadOverlay(t, free, route+"2 }]"); err == nil || !strings.Contains(err.Error(), "repair_rounds of the base allows 1") {
		t.Error("more tries than the base:", err)
	}
	if _, _, err := loadOverlay(t, base("repair_rounds: none"), route+"5 }]"); err == nil || !strings.Contains(err.Error(), "repair_rounds") {
		t.Error("tries without an end in the base:", err)
	}
}
