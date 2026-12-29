package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: http://127.0.0.1:1, token: env:PROOFMILL_TEST }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/b] }
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`

func TestMain(m *testing.M) {
	Trackers, Forges = []string{"file"}, []string{"gitea"}
	Built["sandbox"], Built["gates"] = []string{"docker"}, []string{"builtin"}
	m.Run()
}

func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestGoodConfig(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	if !c.Feature("sandbox").On { // YAML 1.1 would read the key `on` as true
		t.Fatal("the key on was lost")
	}
	if c.Feature("review_agent").On {
		t.Fatal("a feature that is not built must be off")
	}
}

func TestExampleParses(t *testing.T) {
	if _, err := Load("../../examples/factory.example.yaml"); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaRefuses(t *testing.T) {
	for name, text := range map[string]string{
		"literal token":   strings.Replace(good, "env:PROOFMILL_TEST", "abcdef", 1),
		"unknown feature": good + "  teleport: { on: true }\n",
		"yes as boolean":  strings.Replace(good, "on: true", "on: yes", 1),
	} {
		if _, err := load(t, text); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
}

func TestProblems(t *testing.T) {
	for want, text := range map[string]string{
		"start flag --unsafe":     good + "  audit: { on: false }\n",
		"does not have yet":       good + "  review_agent: { on: true }\n",
		"is not defined":          strings.Replace(good, "from: { connection: tickets }", "from: { connection: nope }", 1),
		"does not speak the API":  good + "models:\n  w: { harness: claude-code, provider: openai-compatible, model: m }\n",
		"always stays at propose": strings.Replace(good, "repos: [a/b] }", "repos: [a/b] }\n    autonomy: { default: propose, secrets: auto }", 1),
		"does not list the same":  strings.Replace(good, "repos: [a/b]", "repos: [a/b], order: [a/c]", 1),
	} {
		c, err := load(t, text)
		if err != nil {
			t.Errorf("%s: %v", want, err)
			continue
		}
		if got := strings.Join(c.Problems(), "\n"); !strings.Contains(got, want) {
			t.Errorf("want %q in %q", want, got)
		}
	}
}

func TestUnsafeAndLevels(t *testing.T) {
	text := strings.Replace(good, "repos: [a/b] }", "repos: [a/b] }\n    autonomy: { default: shadow, docs: auto }", 1) + "  audit: { on: false }\n"
	c, err := load(t, text)
	if err != nil {
		t.Fatal(err)
	}
	c.Unsafe = true
	if p := strings.Join(c.Problems(), "\n"); strings.Contains(p, "autonomy") || strings.Contains(p, "audit") {
		t.Error(p)
	}
}

func TestProtectedClassNeverRises(t *testing.T) {
	c := &Config{ExtraProtected: []string{"billing"}}
	r := Route{Autonomy: "auto"}
	for class, want := range map[string]string{"code": "auto", "secrets": "propose", "ci_config": "propose", "billing": "propose"} {
		if got := r.Level(class, c.Protected()); got != want {
			t.Errorf("%s: %s", class, got)
		}
	}
}

func TestOnlyBuiltinProvidersSwitchThemselvesOn(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	defer delete(Built, "scheduler")
	for _, x := range []struct {
		built []string
		on    bool
	}{{nil, false}, {[]string{"exec"}, false}, {[]string{"exec", "builtin"}, true}} {
		Built["scheduler"] = x.built
		if c.Feature("scheduler").On != x.on {
			t.Errorf("providers %v: on is %v", x.built, !x.on)
		}
	}
}

func TestALiteralSecretIsNotShown(t *testing.T) {
	_, err := load(t, good+"models:\n  writer: { harness: stub, provider: stub, model: m, key: \"it's-a-literal\" }\n")
	if err == nil || strings.Contains(err.Error(), "literal") || !strings.Contains(err.Error(), "/models/writer/key") {
		t.Error(err)
	}
}

func TestMisspelledSetting(t *testing.T) {
	const base = "version: 1\nconnections: { t: { type: file, path: t }, f: { type: gitea, url: 'http://127.0.0.1:1', token: 'env:X' } }\n" +
		"routes: [ { from: { connection: t }, to: { connection: f, repos: [a/b] } } ]\nfeatures: { sandbox: { on: true, provider: %q, allow_host: [example.org] } }\n"
	for provider, bad := range map[string]bool{"docker": true, "exec:./mine": false} {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		os.WriteFile(file, fmt.Appendf(nil, base, provider), 0o600)
		if _, err := Load(file); (err != nil) != bad || bad && !strings.Contains(err.Error(), `features.sandbox has no setting "allow_host"`) {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

// The page of settings promises it, and a timer or a service starts the factory from another folder.
func TestCAFileIsNextToTheConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "factory.yaml")
	text := `version: 1
connections:
  near: { type: gitea, url: "https://git.example", token: env:PROOFMILL_X, ca_file: company.pem }
  far: { type: gitea, url: "https://git.example", token: env:PROOFMILL_X, ca_file: /etc/ssl/company.pem }
routes:
  - from: { connection: near, labels: [x] }
    to: { connection: near, repos: [a/b] }
`
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Connections["near"].CAFile; got != filepath.Join(filepath.Dir(file), "company.pem") {
		t.Error("near:", got)
	}
	if got := c.Connections["far"].CAFile; got != "/etc/ssl/company.pem" {
		t.Error("far:", got)
	}
}

// What is silently ignored or wrong in the watch of a release ends in a revert of a good one.
func TestMistakesThatDoctorHasToFind(t *testing.T) {
	was := Built
	Built = map[string][]string{"sandbox": {"docker"}, "after_merge": {"builtin"}, "memory": {"builtin"}, "gates": {"builtin"}, "audit": {"builtin"}}
	t.Cleanup(func() { Built = was })
	base := "version: 1\nconnections:\n  tickets: { type: file, path: tickets }\n  forge: { type: gitea, url: \"http://127.0.0.1:1\", token: \"env:X\" }\n" +
		"routes:\n  - from: { connection: tickets }\n    to: { connection: forge, repos: [team/shop] }\nfeatures:\n"
	watch := func(repo, kind, ref string) string {
		return base + "  after_merge: { on: true, targets: { " + repo + ": [{ kind: " + kind + ", ref: \"" + ref + "\" }] } }\n"
	}
	for name, c := range map[string]struct{ text, want string }{
		"good":              {watch("team/shop", "http", "https://shop.example.com/healthz"), ""},
		"good pipeline":     {watch("team/shop", "pipeline", "main"), ""},
		"good plan":         {watch("team/shop", "terraform_state", "./plans/shop.json"), ""},
		"no scheme":         {watch("team/shop", "http", "127.0.0.1:4460/healthz"), "ref"},
		"scheme misspelled": {watch("team/shop", "argocd", "htps://argocd.example.com/x"), "ref"},
		"unknown repo":      {watch("team/shpo", "pipeline", "main"), "team/shpo"},
		"no owner":          {base + "  memory: { on: true, repo: lessons }\n", "repo"},
		"good memory":       {base + "  memory: { on: true, repo: group/sub/lessons }\n", ""},
		"port too high":     {watch("team/shop", "http", "http://127.0.0.1:99999/h"), "address"},
		"space in the host": {watch("team/shop", "http", "http://exa mple/h"), "address"},
		"no host":           {watch("team/shop", "http", "http://:80/h"), "address"},
		"open bracket":      {watch("team/shop", "http", "http://[::1/h"), "address"},
		"plan elsewhere":    {watch("team/shop", "terraform_state", "htp://x/y"), "address"},
		"good IPv6":         {watch("team/shop", "http", "http://[::1]:8080/h"), ""},
		"good capitals":     {watch("team/shop", "http", "HTTPS://Shop.example.com"), ""},
		"end mark":          {watch("team/shop", "pipeline", "main") + "---\n", ""},
		"only a comment":    {watch("team/shop", "pipeline", "main") + "---\n# the end\n", ""},
		"third document":    {watch("team/shop", "pipeline", "main") + "---\n---\nlimits: { nonsense: 1 }\n", "more than one document"},
		"second document":   {base + "  memory: { on: false }\n---\nlimits: { nonsense: 1 }\n", "more than one document"},
	} {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		if err := os.WriteFile(file, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ""
		if conf, err := Load(file); err != nil {
			got = err.Error()
		} else {
			got = strings.Join(conf.Problems(), " ")
		}
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: want %q, got %q", name, c.want, got)
		}
	}
}

func TestRecover(t *testing.T) {
	set := func(recover, limits string) string {
		text := good + limits
		if recover != "" {
			text = strings.Replace(text, "routes:\n  - ", "routes:\n  - recover: "+recover+"\n    ", 1)
			if !strings.Contains(text, "recover") {
				t.Fatal("the text of the test has another form now")
			}
		}
		return text
	}
	for name, c := range map[string]struct {
		recover, limits string
		want            int
	}{
		"nothing set":         {"", "", 3},
		"only the old limit":  {"", "limits: { repair_rounds: 1 }\n", 1},
		"the project decides": {"5", "limits: { repair_rounds: 1 }\n", 5},
		"off":                 {"0", "", 0},
	} {
		got, err := load(t, set(c.recover, c.limits))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if n := got.Tries(got.Routes[0]); n != c.want {
			t.Errorf("%s: %d tries, want %d", name, n, c.want)
		}
	}
	for _, bad := range []string{"6", "-1", "1.5", "'2'", "yes", "null", ".inf", ".nan"} {
		if _, err := load(t, set(bad, "")); err == nil || !strings.Contains(err.Error(), "recover of route 1 must be a whole number from 0 to 5") {
			t.Errorf("recover: %s gives %v", bad, err)
		}
	}
}
