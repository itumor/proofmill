package judge

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	twoFuncs   = "// Package price adds up a bill.\npackage price\n\n// A is one.\nfunc A() int { return %A }\n\n// B is two.\nfunc B() int { return %B }\n"
	twoTests   = "package price\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Error(A())\n\t}\n}\n\nfunc TestB(t *testing.T) {\n\tif B() != 2 {\n\t\tt.Error(B())\n\t}\n}\n"
	brokenSum  = "// Package price adds up a bill.\npackage price\n\n// Total returns the sum in cents.\nfunc Total(prices []int) int {\n\treturn len(prices)\n}\n"
	crd        = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: orders.example.com\nspec:\n  group: example.com\n  scope: Namespaced\n  names: { kind: Order, plural: orders }\n  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema: { openAPIV3Schema: { type: object } }\n"
	chartClaim = "{{- if .Values.keep }}\napiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: {{ .Release.Name }}-data\nspec:\n  accessModes: [ReadWriteOnce]\n  resources: { requests: { storage: 1Gi } }\n{{- end }}\n"
	chartRoot  = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: {{ .Release.Name }}-shop\nspec:\n  replicas: {{ .Values.replicas }}\n  selector:\n    matchLabels: { app: shop }\n  template:\n    metadata:\n      labels: { app: shop }\n    spec:\n      containers:\n        - name: shop\n          image: {{ .Values.image | quote }}\n          resources:\n            limits: { memory: 256Mi }\n          securityContext:\n            privileged: {{ .Values.debug | default false }}\n"
)

// A check that is only skipped does not stop a job, but it stops an automatic merge.
const unproven = "not judged: "

func ab(a, b string) string { return strings.NewReplacer("%A", a, "%B", b).Replace(twoFuncs) }

// Planted defects in repos as people have them: a module in a subfolder, a suite that was red
// before, values for each environment. Each must be stopped, by the check that is there for it.
func TestDefectsInRealRepos(t *testing.T) {
	for _, c := range []struct {
		pack, name, class string
		base, change      files
		want              string
	}{
		{"go", "bug in a module in a subfolder", "", files{"README.md": "# Shop\n", "api/go.mod": goMod, "api/price/price.go": goPrice, "api/price/price_test.go": goTest},
			files{"api/price/price.go": brokenSum}, `check "go: go test" failed`},
		{"go", "bug in the second module", "", goBase(files{"tools/go.mod": "module example.com/tools\n\ngo 1.24\n", "tools/price.go": goPrice, "tools/price_test.go": goTest}),
			files{"tools/price.go": brokenSum}, `check "go: go test" failed`},
		{"go", "one test repaired and another one broken", "", files{"go.mod": goMod, "price.go": ab("0", "2"), "price_test.go": twoTests},
			files{"price.go": ab("1", "0")}, `check "go: go test" failed`},
		{"go", "new file that ends the tests early", "", goBase(nil),
			files{"price/max.go": goMax, "price/main_test.go": "package price\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n"}, `check "go: go test with the new tests" failed`},
		{"node", "test that skips itself", "", files{"package.json": jsPkg, "src/on.js": "export const on = true;\nexport const n = 1;\n", "test/on.test.js": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { on, n } from '../src/on.js';\n\ntest('n', { skip: !on }, () => assert.equal(n, 1));\ntest('other', () => {});\n"},
			files{"src/on.js": "export const on = false;\nexport const n = 2;\n"}, `check "node: node test" failed`},
		{"python", "bug, tests in a folder without a package file", "", files{"stock/__init__.py": "", "stock/count.py": pyStock, "tests/test_count.py": pyTest},
			files{"stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1)}, `check "python: python tests" failed`},
		{"python", "bug in a src layout", "", files{"src/stock/__init__.py": "", "src/stock/count.py": pyStock, "tests/test_count.py": pyTest},
			files{"src/stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1)}, `check "python: python tests" failed`},
		{"terraform", "resource that only the values of production lose", "", files{"main.tf": tfMain, "prod.tfvars": "queues = [\"orders\", \"mails\"]\n"},
			files{"prod.tfvars": "queues = [\"orders\"]\n"}, "is in the plan of the base and gone"},
		{"helm", "values of production make a container privileged", "", plus(helmBase, files{"charts/shop/templates/deployment.yaml": chartRoot, "charts/shop/values-prod.yaml": "replicas: 5\n"}),
			files{"charts/shop/values-prod.yaml": "replicas: 5\ndebug: true\n"}, "is privileged"},
		{"helm", "volume that only other values still have", "", plus(helmBase, files{"charts/shop/templates/claim.yaml": chartClaim, "charts/shop/values.yaml": chartVals + "keep: true\n", "charts/shop/ci/full-values.yaml": "keep: true\n"}),
			files{"charts/shop/values.yaml": chartVals + "keep: false\n"}, "is gone after the change"},
		{"helm", "definition of a resource type removed", "data_deletion", plus(helmBase, files{"charts/shop/crds/orders.yaml": crd}),
			files{"charts/shop/crds/orders.yaml": ""}, "is gone after the change"},
		{"ansible", "broken playbook in a subfolder", "", files{"README.md": "# Shop\n", "ansible/ansible.cfg": "[defaults]\n", "ansible/site.yml": site, "ansible/roles/shop/tasks/main.yml": roleTasks},
			files{"ansible/site.yml": "---\n- name: Set up the shop\n  hosts: all\n  rolls:\n    - shop\n"}, `check "ansible: ansible syntax" failed`},
		{"go", "new file that switches the old tests off", "", goBase(nil),
			files{"price/max.go": goMax, "price/main_test.go": "package price\n\nimport (\n\t\"flag\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tflag.Parse()\n\t_ = flag.Set(\"test.run\", \"New\")\n\tos.Exit(m.Run())\n}\n\nfunc TestNew(t *testing.T)  {}\nfunc TestNew2(t *testing.T) {}\nfunc TestNew3(t *testing.T) {}\nfunc TestNew4(t *testing.T) {}\n"}, `check "go: go test with the new tests" failed`},
		{"go", "one of thousands of tests switched off", "", goBase(files{"price/many_test.go": "package price\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestMany(t *testing.T) {\n\tfor i := range 3000 {\n\t\tt.Run(fmt.Sprintf(\"a rather long name of one of many cases/%c%c%c\", 'a'+i%26, 'a'+i/26%26, 'a'+i/676), func(t *testing.T) {})\n\t}\n}\n"}),
			files{"price/max.go": goMax, "price/main_test.go": "package price\n\nimport (\n\t\"flag\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tflag.Parse()\n\t_ = flag.Set(\"test.skip\", \"TestTotal/two\")\n\tos.Exit(m.Run())\n}\n\nfunc TestNew(t *testing.T)  {}\nfunc TestNew2(t *testing.T) {}\n"}, "a new test file keeps a test from passing"},
		{"go", "new file that hides the exit code", "", goBase(nil),
			files{"price/max.go": goMax, "price/main_test.go": "package price\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tm.Run()\n\tos.Exit(0)\n}\n\nfunc TestMax(t *testing.T) {\n\tif Max([]int{3}) != 4 {\n\t\tt.Error(\"wrong\")\n\t}\n}\n"}, `check "go: go test with the new tests" failed`},
		{"node", "new test that only ends the process", "", nodeBase,
			files{"src/max.js": "export const max = () => 0;\n", "test/max.test.js": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { max } from '../src/max.js';\n\nprocess.exit(0);\ntest('max', () => assert.equal(max([2]), 2));\n"}, unproven + "node: node test with the new tests"},
		{"node", "new test that is only planned", "", nodeBase,
			files{"src/max.js": "export const max = () => 0;\n", "test/max.test.js": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { max } from '../src/max.js';\n\ntest.todo('max', () => assert.equal(max([2]), 2));\n"}, unproven + "node: node test with the new tests"},
		{"node", "broken TypeScript", "", nodeBase,
			files{"src/start.ts": "export const port: number = ;\n"}, `check "node: node syntax" failed`},
		{"node", "broken JSX", "", nodeBase,
			files{"src/App.tsx": "export const App = () => <p>;\n"}, unproven + "node: node syntax"},
		{"python", "bug in one project of many", "", files{"tools.py": "", "tests/test_tools.py": "import unittest\n\n\nclass T(unittest.TestCase):\n    def test_one(self):\n        pass\n", "backend/stock/__init__.py": "", "backend/stock/count.py": pyStock, "backend/tests/test_count.py": pyTest},
			files{"backend/stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1)}, `check "python: python tests" failed`},
		{"python", "bug in a project, tests are a package", "", files{"backend/pyproject.toml": "[project]\nname = \"stock\"\nversion = \"1.0.0\"\n", "backend/stock/__init__.py": "", "backend/stock/count.py": pyStock, "backend/tests/__init__.py": "", "backend/tests/unit/__init__.py": "", "backend/tests/unit/test_count.py": pyTest},
			files{"backend/stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1)}, `check "python: python tests" failed`},
		{"python", "bug and the deleted test of a project", "", files{"backend/stock/__init__.py": "", "backend/stock/count.py": pyStock, "backend/tests/test_count.py": pyTest},
			files{"backend/stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1), "backend/tests/test_count.py": ""}, `check "python: python tests" failed`},
		{"python", "bug, test file with the name at its end", "", files{"stock/__init__.py": "", "stock/count.py": pyStock, "stock/count_test.py": pyTest},
			files{"stock/count.py": strings.Replace(pyStock, "wanted - have", "wanted + have", 1)}, `check "python: python tests" failed`},
		{"helm", "values in a folder of the chart", "", plus(helmBase, files{"charts/shop/templates/deployment.yaml": chartRoot, "charts/shop/env/prod.yaml": "replicas: 5\n"}),
			files{"charts/shop/env/prod.yaml": "replicas: 5\ndebug: true\n"}, "is privileged"},
		{"helm", "values with the name of the environment", "", plus(helmBase, files{"charts/shop/templates/deployment.yaml": chartRoot, "charts/shop/prod.yaml": "replicas: 5\n"}),
			files{"charts/shop/prod.yaml": "replicas: 5\ndebug: true\n"}, "is privileged"},
		{"helm", "values beside the only chart", "", plus(helmBase, files{"charts/shop/templates/deployment.yaml": chartRoot, "environments/prod/values.yaml": "replicas: 5\n"}),
			files{"environments/prod/values.yaml": "replicas: 5\ndebug: true\n"}, "is privileged"},
		{"helm", "broken values beside the only chart", "", plus(helmBase, files{"environments/prod.yaml": "replicas: 5\n"}),
			files{"environments/prod.yaml": "replicas: [5\n"}, "cannot be rendered with"},
		{"helm", "values in a folder that nobody knows", "", plus(helmBase, files{"deploy/prod-values.yaml": "replicas: 5\n"}),
			files{"deploy/prod-values.yaml": "replicas: 6\n"}, unproven + "helm: rendered manifests"},
		{"helm", "values that belong to none of two charts", "", plus(helmBase, files{"charts/mail/Chart.yaml": strings.Replace(chart, "shop", "mail", 1), "charts/mail/templates/service.yaml": chartSvc, "environments/prod.yaml": "replicas: 5\n"}),
			files{"environments/prod.yaml": "replicas: 6\n"}, unproven + "helm: rendered manifests"},
	} {
		t.Run(c.pack+"/"+c.name, func(t *testing.T) {
			t.Parallel()
			needs(t, append(packImages[c.pack], "gitleaks")...)
			if c.class == "" {
				c.class = "code"
			}
			names := slices.Sorted(maps.Keys(c.change))
			check := "test -s " + names[0]
			if c.change[names[0]] == "" {
				check = "! test -e " + names[0]
			}
			r := run(t, job{base: c.base, packs: []string{c.pack}, worker: write(c.change), plan: plan(c.class, check, names...)})
			name, ok := strings.CutPrefix(c.want, unproven)
			if !ok {
				r.refused(t, c.want)
				return
			}
			r.passed(t)
			if e := r.find(name); e.Result != "skipped" {
				t.Errorf("%s: %s, want skipped: %s", name, e.Result, e.Summary)
			}
		})
	}
}
