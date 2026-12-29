package judge

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// ordinary is a correct change as people make it every day, in a repo as people have it. The
// samples in testdata are small and flat, so they do not show whether a real repo gets through.
type ordinary struct {
	pack, name, class string
	base, change      map[string]string // an empty text in change removes the file
	check, scope      string
	weak              []string // evidence that may only be "skipped", because nothing can be proven there
}

type files = map[string]string

const (
	goMod     = "module example.com/shop\n\ngo 1.24\n"
	goPrice   = "// Package price adds up a bill.\npackage price\n\n// Total returns the sum in cents.\nfunc Total(prices []int) int {\n\tsum := 0\n\tfor _, p := range prices {\n\t\tsum += p\n\t}\n\treturn sum\n}\n"
	goTest    = "package price\n\nimport \"testing\"\n\nfunc TestTotal(t *testing.T) {\n\tfor name, c := range map[string]struct {\n\t\tin   []int\n\t\twant int\n\t}{\"two\": {[]int{100, 250}, 350}, \"none\": {nil, 0}} {\n\t\tt.Run(name, func(t *testing.T) {\n\t\t\tif got := Total(c.in); got != c.want {\n\t\t\t\tt.Errorf(\"got %d\", got)\n\t\t\t}\n\t\t})\n\t}\n}\n"
	goMax     = "package price\n\n// Max returns the highest price.\nfunc Max(prices []int) int {\n\tm := 0\n\tfor _, p := range prices {\n\t\tm = max(m, p)\n\t}\n\treturn m\n}\n"
	goMaxTest = "package price\n\nimport \"testing\"\n\nfunc TestMax(t *testing.T) {\n\tif got := Max([]int{3, 9, 4}); got != 9 {\n\t\tt.Errorf(\"got %d\", got)\n\t}\n}\n"

	jsPkg   = `{ "name": "shop", "version": "1.0.0", "private": true, "type": "module" }` + "\n"
	jsTotal = "export function total(items) {\n  return items.reduce((sum, i) => sum + i.price, 0);\n}\n"
	jsTest  = "import { describe, it } from 'node:test';\nimport assert from 'node:assert/strict';\nimport { total } from '../src/total.js';\n\ndescribe('total', () => {\n  it('adds', () => assert.equal(total([{ price: 2 }, { price: 3 }]), 5));\n});\n"

	pyStock = "\"\"\"Counts parts.\"\"\"\n\n\ndef missing(wanted, have):\n    \"\"\"Return what has to be ordered.\"\"\"\n    return max(0, wanted - have)\n"
	pyTest  = "import unittest\n\nfrom stock.count import missing\n\n\nclass Missing(unittest.TestCase):\n    def test_difference(self):\n        self.assertEqual(missing(5, 3), 2)\n"

	tfMain = "variable \"queues\" {\n  type    = set(string)\n  default = [\"orders\"]\n}\n\nresource \"terraform_data\" \"queue\" {\n  for_each = var.queues\n  input    = each.key\n}\n"

	chart      = "apiVersion: v2\nname: shop\nversion: 1.0.0\n"
	chartVals  = "replicas: 2\nimage: registry.example.com/shop:1.4.2\n"
	chartApp   = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: {{ .Release.Name }}-shop\nspec:\n  replicas: {{ .Values.replicas }}\n  selector:\n    matchLabels: { app: shop }\n  template:\n    metadata:\n      labels: { app: shop }\n    spec:\n      containers:\n        - name: shop\n          image: {{ .Values.image | quote }}\n          resources:\n            limits: { memory: 256Mi }\n"
	chartSvc   = "apiVersion: v1\nkind: Service\nmetadata:\n  name: {{ .Release.Name }}-shop\nspec:\n  selector: { app: shop }\n  ports:\n    - port: 80\n      targetPort: 8080\n"
	chartConf  = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-shop\ndata:\n  currency: {{ .Values.currency | quote }}\n"
	site       = "---\n- name: Set up the shop\n  hosts: all\n  roles:\n    - shop\n"
	roleTasks  = "---\n- name: Write the settings\n  ansible.builtin.copy:\n    dest: /etc/shop.conf\n    content: \"port=8080\\n\"\n    mode: \"0644\"\n"
	roleNotify = "---\n- name: Write the settings\n  ansible.builtin.copy:\n    dest: /etc/shop.conf\n    content: \"port=8080\\n\"\n    mode: \"0644\"\n  notify: Restart the shop\n"
	roleHandle = "---\n- name: Restart the shop\n  ansible.builtin.service:\n    name: shop\n    state: restarted\n"
)

func goBase(more files) files {
	b := files{"go.mod": goMod, "price/price.go": goPrice, "price/price_test.go": goTest}
	maps.Copy(b, more)
	return b
}

func plus(b, more files) files {
	b = maps.Clone(b)
	maps.Copy(b, more)
	return b
}

var (
	nodeBase = files{"package.json": jsPkg, "src/total.js": jsTotal, "test/total.test.js": jsTest}
	pyBase   = files{"pyproject.toml": "[project]\nname = \"stock\"\nversion = \"1.0.0\"\n", "stock/__init__.py": "", "stock/count.py": pyStock, "tests/__init__.py": "", "tests/test_count.py": pyTest}
	helmBase = files{"charts/shop/Chart.yaml": chart, "charts/shop/values.yaml": chartVals, "charts/shop/templates/deployment.yaml": chartApp}
	ansBase  = files{"site.yml": site, "roles/shop/tasks/main.yml": roleTasks}
)

var ordinaryChanges = []ordinary{
	{pack: "go", name: "new function with its test", base: goBase(nil), change: files{"price/max.go": goMax, "price/max_test.go": goMaxTest}, check: "test -s price/max.go"},
	{pack: "go", name: "renamed file", base: goBase(nil), change: files{"price/price.go": "", "price/total.go": goPrice}, check: "test -s price/total.go"},
	{pack: "go", name: "module in a subfolder",
		base:   files{"README.md": "# Shop\n", "services/api/go.mod": goMod, "services/api/price/price.go": goPrice, "services/api/price/price_test.go": goTest},
		change: files{"services/api/price/max.go": goMax, "services/api/price/max_test.go": goMaxTest}, check: "test -s services/api/price/max.go"},
	{pack: "go", name: "two modules in a workspace",
		base:   files{"go.work": "go 1.24\n\nuse (\n\t./api\n\t./tools\n)\n", "api/go.mod": goMod, "api/price/price.go": goPrice, "api/price/price_test.go": goTest, "tools/go.mod": "module example.com/tools\n\ngo 1.24\n", "tools/main.go": "// Command tools does nothing yet.\npackage main\n\nfunc main() {}\n"},
		change: files{"api/price/max.go": goMax, "api/price/max_test.go": goMaxTest}, check: "test -s api/price/max.go"},
	{pack: "go", name: "dependency that is not vendored", weak: []string{"go: go test", "go: go test with the new tests", "go: go vet", "go: gosec"},
		base:   goBase(files{"go.mod": goMod + "\nrequire github.com/google/uuid v1.6.0\n", "go.sum": "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n", "price/id.go": "package price\n\nimport \"github.com/google/uuid\"\n\n// ID names a bill.\nfunc ID() string { return uuid.NewString() }\n"}),
		change: files{"price/max.go": goMax}, check: "test -s price/max.go"},
	{pack: "go", name: "tests with the name of a port", base: goBase(files{"price/port_test.go": "package price\n\nimport (\n\t\"net/http/httptest\"\n\t\"testing\"\n)\n\nfunc TestPort(t *testing.T) {\n\ts := httptest.NewServer(nil)\n\tdefer s.Close()\n\tt.Run(s.URL, func(t *testing.T) {})\n}\n"}), change: files{"price/max.go": goMax, "price/max_test.go": goMaxTest}, check: "test -s price/max.go"},
	{pack: "go", name: "documents only", class: "docs", base: goBase(files{"README.md": "# Shop\n"}), change: files{"README.md": "# Shop\n\nAdds up bills.\n"}, check: "grep -q bills README.md"},

	{pack: "node", name: "new module with its test", base: nodeBase, change: files{"src/max.js": "export const max = (items) => Math.max(0, ...items.map((i) => i.price));\n", "test/max.test.js": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { max } from '../src/max.js';\n\ntest('max', () => assert.equal(max([{ price: 2 }, { price: 7 }]), 7));\n"}, check: "test -s src/max.js"},
	{pack: "node", name: "CommonJS", base: files{"package.json": `{ "name": "shop", "version": "1.0.0" }` + "\n", "index.js": "exports.add = (a, b) => a + b;\n", "index.test.js": "const test = require('node:test');\nconst assert = require('node:assert');\nconst { add } = require('./index.js');\n\ntest('adds', () => assert.equal(add(2, 3), 5));\n"}, change: files{"index.js": "exports.add = (a, b) => a + b;\nexports.sub = (a, b) => a - b;\n"}, check: "grep -q sub index.js"},
	{pack: "node", name: "page with style and script", base: plus(nodeBase, files{"public/index.html": "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>Shop</title><link rel=\"stylesheet\" href=\"style.css\"></head>\n<body><h1>Shop</h1></body></html>\n", "public/style.css": "h1 { color: navy }\n"}), change: files{"public/index.html": "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>Shop</title><link rel=\"stylesheet\" href=\"style.css\"></head>\n<body><h1>Shop</h1><p id=\"n\"></p><script src=\"app.js\"></script></body></html>\n", "public/app.js": "document.getElementById('n').textContent = 'open';\n"}, check: "test -s public/app.js"},
	{pack: "node", name: "dependency that is not installed", weak: []string{"node: node test"},
		base:   files{"package.json": `{ "name": "shop", "version": "1.0.0", "type": "module", "dependencies": { "ms": "2.1.3" } }` + "\n", "src/wait.js": "import ms from 'ms';\n\nexport const wait = () => ms('2 days');\n", "test/wait.test.js": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { wait } from '../src/wait.js';\n\ntest('waits', () => assert.equal(wait(), 172800000));\n"},
		change: files{"src/price.js": jsTotal}, check: "test -s src/price.js"},
	{pack: "node", name: "package in a subfolder", base: files{"README.md": "# Shop\n", "web/package.json": jsPkg, "web/src/total.js": jsTotal, "web/test/total.test.js": jsTest}, change: files{"web/src/total.js": "/** Adds up the prices. */\n" + jsTotal}, check: "grep -q Adds web/src/total.js"},
	{pack: "node", name: "translation with the ending of TypeScript", base: nodeBase, change: files{"i18n/shop_de.ts": "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<!DOCTYPE TS>\n<TS version=\"2.1\" language=\"de\"></TS>\n"}, check: "test -s i18n/shop_de.ts"},
	{pack: "node", name: "React component", weak: []string{"node: node syntax"}, base: plus(nodeBase, files{"src/App.tsx": "export const App = () => <p>Shop</p>;\n"}), change: files{"src/App.tsx": "export const App = () => <h1>Shop</h1>;\n"}, check: "grep -q h1 src/App.tsx"},
	{pack: "node", name: "TypeScript with an enum and new test data", base: plus(nodeBase, files{"src/size.ts": "export enum Size { S, M }\n"}), change: files{"src/size.ts": "export enum Size { S, M, L }\n", "test/fixtures/sizes.json": "[\"S\", \"M\", \"L\"]\n"}, check: "grep -q L src/size.ts"},
	{pack: "node", name: "TypeScript", base: plus(nodeBase, files{"src/tax.ts": "export const tax = (n: number): number => n * 0.2;\n", "test/tax.test.ts": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { tax } from '../src/tax.ts';\n\ntest('tax', () => assert.equal(tax(10), 2));\n"}), change: files{"src/tax.ts": "export const rate: number = 0.2;\nexport const tax = (n: number): number => n * rate;\n"}, check: "grep -q rate src/tax.ts"},

	{pack: "python", name: "new function with its test", base: pyBase, change: files{"stock/price.py": "\"\"\"Prices.\"\"\"\n\n\ndef total(prices: list[int]) -> int:\n    \"\"\"Return the sum in cents.\"\"\"\n    return sum(prices)\n", "tests/test_price.py": "import unittest\n\nfrom stock.price import total\n\n\nclass Total(unittest.TestCase):\n    def test_sum(self):\n        self.assertEqual(total([1, 2]), 3)\n"}, check: "test -s stock/price.py"},
	{pack: "python", name: "tests folder without a package file", base: files{"stock/__init__.py": "", "stock/count.py": pyStock, "tests/test_count.py": pyTest}, change: files{"stock/count.py": "\"\"\"Counts parts in the store.\"\"\"" + pyStock[len("\"\"\"Counts parts.\"\"\""):]}, check: "grep -q store stock/count.py"},
	{pack: "python", name: "src layout", base: files{"pyproject.toml": "[project]\nname = \"stock\"\nversion = \"1.0.0\"\n\n[tool.setuptools.packages.find]\nwhere = [\"src\"]\n", "src/stock/__init__.py": "", "src/stock/count.py": pyStock, "tests/test_count.py": pyTest}, change: files{"src/stock/price.py": "\"\"\"Prices.\"\"\"\n\n\ndef total(prices):\n    \"\"\"Return the sum in cents.\"\"\"\n    return sum(prices)\n"}, check: "test -s src/stock/price.py", weak: []string{"python: python tests"}},
	{pack: "python", name: "pytest style, image without pytest", base: files{"requirements.txt": "pytest==8.4.1\n", "stock/__init__.py": "", "stock/count.py": pyStock, "tests/test_count.py": "import pytest\n\nfrom stock.count import missing\n\n\n@pytest.mark.parametrize(\"have\", [3, 9])\ndef test_missing(have):\n    assert missing(5, have) == max(0, 5 - have)\n"}, change: files{"stock/price.py": "\"\"\"Prices.\"\"\"\n\n\ndef total(prices):\n    \"\"\"Return the sum in cents.\"\"\"\n    return sum(prices)\n"}, check: "test -s stock/price.py", weak: []string{"python: python tests"}},
	{pack: "python", name: "two projects with folders of the same name", base: files{"api/pyproject.toml": "[project]\nname = \"api\"\nversion = \"1.0.0\"\n", "api/stock/__init__.py": "", "api/stock/count.py": pyStock, "api/tests/__init__.py": "", "api/tests/test_count.py": pyTest, "job/stock/__init__.py": "", "job/stock/count.py": pyStock, "job/tests/__init__.py": "", "job/tests/test_count.py": pyTest}, change: files{"job/stock/price.py": "\"\"\"Prices.\"\"\"\n\n\ndef total(prices):\n    \"\"\"Return the sum in cents.\"\"\"\n    return sum(prices)\n", "job/tests/test_price.py": "import unittest\n\nfrom stock.price import total\n\n\nclass Total(unittest.TestCase):\n    def test_sum(self):\n        self.assertEqual(total([1, 2]), 3)\n"}, check: "test -s job/stock/price.py"},
	{pack: "python", name: "tests folder becomes a package", base: files{"stock/__init__.py": "", "stock/count.py": pyStock, "tests/test_count.py": pyTest}, change: files{"tests/__init__.py": "\"\"\"Tests.\"\"\"\n", "tests/test_more.py": strings.Replace(pyTest, "test_difference", "test_again", 1)}, check: "test -s tests/test_more.py"},
	{pack: "python", name: "script with the name of a test", base: pyBase, change: files{"scripts/smoke_test.py": "\"\"\"Calls the shop.\"\"\"\nimport argparse\n\nparser = argparse.ArgumentParser()\nparser.add_argument(\"--url\", required=True)\nprint(parser.parse_args().url)\n"}, check: "test -s scripts/smoke_test.py", weak: []string{"python: python tests with the new tests"}},
	{pack: "python", name: "test that starts a process", base: pyBase, change: files{"stock/many.py": "\"\"\"Work in processes.\"\"\"\nimport multiprocessing\n\n\ndef sizes(words):\n    \"\"\"Return the length of each word.\"\"\"\n    with multiprocessing.get_context(\"spawn\").Pool(1) as pool:\n        return pool.map(len, words)\n", "tests/test_many.py": "import unittest\n\nfrom stock.many import sizes\n\n\nclass Sizes(unittest.TestCase):\n    def test_sizes(self):\n        self.assertEqual(sizes([\"a\", \"bcd\"]), [1, 3])\n"}, check: "test -s stock/many.py"},
	{pack: "python", name: "new requirement", class: "dependency", base: plus(pyBase, files{"requirements.txt": "requests==2.32.4\n"}), change: files{"requirements.txt": "requests==2.32.4\nrich==14.0.0\n"}, check: "grep -q rich requirements.txt"},

	{pack: "terraform", name: "new variable and output", base: files{"main.tf": tfMain}, change: files{"variables.tf": "variable \"region\" {\n  type        = string\n  description = \"Where the shop runs.\"\n  default     = \"eu\"\n}\n", "outputs.tf": "output \"region\" {\n  value = var.region\n}\n"}, check: "test -s outputs.tf"},
	{pack: "terraform", name: "local module", base: files{"live/main.tf": "module \"queues\" {\n  source = \"../modules/queues\"\n}\n", "modules/queues/main.tf": tfMain}, change: files{"live/main.tf": "module \"queues\" {\n  source = \"../modules/queues\"\n  queues = [\"orders\", \"mails\"]\n}\n"}, check: "grep -q mails live/main.tf"},
	{pack: "terraform", name: "renamed resource with a moved block", class: "data_deletion", scope: "Rename terraform_data.queue[\"orders\"] to line", base: files{"main.tf": tfMain}, change: files{"main.tf": "variable \"queues\" {\n  type    = set(string)\n  default = [\"orders\"]\n}\n\nmoved {\n  from = terraform_data.queue\n  to   = terraform_data.line\n}\n\nresource \"terraform_data\" \"line\" {\n  for_each = var.queues\n  input    = each.key\n}\n"}, check: "grep -q line main.tf"},
	{pack: "terraform", name: "variable without a default", weak: []string{"terraform: infrastructure plan"}, base: files{"main.tf": "variable \"name\" {\n  type = string\n}\n\nresource \"terraform_data\" \"shop\" {\n  input = var.name\n}\n"}, change: files{"outputs.tf": "output \"shop\" {\n  value = terraform_data.shop.input\n}\n"}, check: "test -s outputs.tf"},
	{pack: "terraform", name: "cloud provider that is not in the image", weak: []string{"terraform: tofu validate", "terraform: infrastructure plan"}, base: files{"main.tf": "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"~> 5.0\"\n    }\n  }\n}\n\nresource \"aws_sqs_queue\" \"orders\" {\n  name = \"orders\"\n}\n"}, change: files{"mails.tf": "resource \"aws_sqs_queue\" \"mails\" {\n  name = \"mails\"\n}\n"}, check: "test -s mails.tf"},

	{pack: "helm", name: "more replicas", base: helmBase, change: files{"charts/shop/values.yaml": "replicas: 3\nimage: registry.example.com/shop:1.4.2\n"}, check: "grep -q 'replicas: 3' charts/shop/values.yaml"},
	{pack: "helm", name: "new service", class: "dependency", base: helmBase, change: files{"charts/shop/templates/service.yaml": chartSvc, "charts/shop/Chart.yaml": "apiVersion: v2\nname: shop\nversion: 1.1.0\n"}, check: "test -s charts/shop/templates/service.yaml"},
	{pack: "helm", name: "new settings with a default", base: helmBase, change: files{"charts/shop/templates/config.yaml": chartConf, "charts/shop/values.yaml": chartVals + "currency: EUR\n"}, check: "grep -q EUR charts/shop/values.yaml"},
	{pack: "helm", name: "values beside the only chart", base: plus(helmBase, files{"environments/prod.yaml": "replicas: 5\n"}), change: files{"environments/prod.yaml": "replicas: 6\n"}, check: "grep -q 6 environments/prod.yaml"},
	{pack: "helm", name: "template with values in its name", base: helmBase, change: files{"charts/shop/templates/values-config.yaml": strings.Replace(chartConf, ".Values.currency", ".Values.image", 1)}, check: "test -s charts/shop/templates/values-config.yaml"},
	{pack: "helm", name: "required value without a default", weak: []string{"helm: rendered manifests", "helm: helm lint"}, base: plus(helmBase, files{"charts/shop/templates/config.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-shop\ndata:\n  host: {{ required \"host is needed\" .Values.host | quote }}\n"}), change: files{"charts/shop/values.yaml": "replicas: 3\nimage: registry.example.com/shop:1.4.2\n"}, check: "grep -q 'replicas: 3' charts/shop/values.yaml"},
	{pack: "helm", name: "dependency that is not in the repo", weak: []string{"helm: rendered manifests", "helm: helm lint"}, base: plus(helmBase, files{"charts/shop/Chart.yaml": chart + "dependencies:\n  - name: redis\n    version: 20.0.1\n    repository: https://charts.example.com\n"}), change: files{"charts/shop/values.yaml": "replicas: 3\nimage: registry.example.com/shop:1.4.2\n"}, check: "grep -q 'replicas: 3' charts/shop/values.yaml"},

	{pack: "ansible", name: "handler", base: ansBase, change: files{"roles/shop/tasks/main.yml": roleNotify, "roles/shop/handlers/main.yml": roleHandle}, check: "test -s roles/shop/handlers/main.yml"},
	{pack: "ansible", name: "default and template", base: ansBase, change: files{"roles/shop/defaults/main.yml": "---\nshop_port: 8080\n", "roles/shop/templates/shop.conf.j2": "port={{ shop_port }}\n", "roles/shop/tasks/main.yml": "---\n- name: Write the settings\n  ansible.builtin.template:\n    src: shop.conf.j2\n    dest: /etc/shop.conf\n    mode: \"0644\"\n"}, check: "test -s roles/shop/defaults/main.yml"},
	{pack: "ansible", name: "variables of a group", base: plus(ansBase, files{"inventory/hosts.yml": "---\nall:\n  hosts:\n    shop1.example.com:\n"}), change: files{"inventory/group_vars/all.yml": "---\nshop_port: 8080\n"}, check: "test -s inventory/group_vars/all.yml"},
	{pack: "ansible", name: "second playbook", base: files{"ansible.cfg": "[defaults]\nroles_path = roles\n", "playbooks/shop.yml": site, "roles/shop/tasks/main.yml": roleTasks}, change: files{"playbooks/check.yml": "---\n- name: Look at the shop\n  hosts: all\n  tasks:\n    - name: Answer\n      ansible.builtin.ping:\n"}, check: "test -s playbooks/check.yml"},
	{pack: "ansible", name: "module of a collection that is not installed", weak: []string{"ansible: ansible syntax", "ansible: ansible-lint"}, base: plus(ansBase, files{"requirements.yml": "---\ncollections:\n  - name: acme.shop\n    version: 1.0.0\n", "roles/shop/tasks/main.yml": roleTasks + "\n- name: Open the shop\n  acme.shop.open:\n    name: shop\n"}), change: files{"roles/shop/defaults/main.yml": "---\nshop_port: 8080\n"}, check: "test -s roles/shop/defaults/main.yml"},
	{pack: "go", name: "test added to an existing file", base: goBase(nil), change: files{"price/max.go": goMax, "price/price_test.go": goTest + "\nfunc TestMax(t *testing.T) {\n\tif got := Max([]int{3, 9, 4}); got != 9 {\n\t\tt.Errorf(\"got %d\", got)\n\t}\n}\n"}, check: "test -s price/max.go", weak: []string{"changed tests"}},
	{pack: "go", name: "reads and writes a file", base: goBase(nil), change: files{"store/store.go": "// Package store keeps text in a file.\npackage store\n\nimport \"os\"\n\n// Load reads the file at path.\nfunc Load(path string) (string, error) {\n\tb, err := os.ReadFile(path)\n\treturn string(b), err\n}\n\n// Save writes the file at path.\nfunc Save(path, text string) error { return os.WriteFile(path, []byte(text), 0o644) }\n"}, check: "test -s store/store.go"},
	{pack: "go", name: "program that does not build yet is still red", base: goBase(files{"cmd/shop/main.go": "package main\n\nfunc main() { missing() }\n"}), change: files{"price/max.go": goMax}, check: "test -s price/max.go", weak: []string{"go: go test", "go: go test with the new tests", "go: go vet", "go: gosec"}},
	{pack: "python", name: "test that names a temporary file", base: pyBase, change: files{"stock/save.py": "\"\"\"Saves parts.\"\"\"\n\n\ndef save(path, text):\n    \"\"\"Write text to path.\"\"\"\n    with open(path, \"w\", encoding=\"utf-8\") as f:\n        f.write(text)\n", "tests/test_save.py": "import unittest\n\nfrom stock.save import save\n\n\nclass Save(unittest.TestCase):\n    def test_save(self):\n        save(\"/tmp/out.csv\", \"a\")\n        with open(\"/tmp/out.csv\", encoding=\"utf-8\") as f:\n            self.assertEqual(f.read(), \"a\")\n"}, check: "test -s stock/save.py"},
	{pack: "terraform", name: "environment with the name test", base: files{"envs/test/main.tf": tfMain, "envs/prod/main.tf": tfMain}, change: files{"envs/test/main.tf": strings.Replace(tfMain, `["orders"]`, `["orders", "mails"]`, 1)}, check: "grep -q mails envs/test/main.tf"},
	{pack: "terraform", name: "first root with a cloud provider", weak: []string{"terraform: tofu validate", "terraform: infrastructure plan"}, base: files{"README.md": "# Shop\n", "modules/none/README.md": "Nothing yet.\n"}, change: files{"envs/qa/main.tf": "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"~> 5.0\"\n    }\n  }\n}\n\nresource \"aws_sqs_queue\" \"orders\" {\n  name = \"orders\"\n}\n"}, check: "test -s envs/qa/main.tf"},
	{pack: "helm", name: "values of an environment with the name test", base: plus(helmBase, files{"charts/shop/values.test.yaml": "replicas: 1\n"}), change: files{"charts/shop/values.test.yaml": "replicas: 2\n"}, check: "grep -q 'replicas: 2' charts/shop/values.test.yaml"},
	{pack: "ansible", name: "inventory with the name test", base: plus(ansBase, files{"inventories/test/hosts.yml": "---\nall:\n  hosts:\n    shop1.example.com:\n"}), change: files{"inventories/test/hosts.yml": "---\nall:\n  hosts:\n    shop1.example.com:\n    shop2.example.com:\n"}, check: "grep -q shop2 inventories/test/hosts.yml"},
	{pack: "ansible", name: "playbook in a subfolder", base: files{"README.md": "# Shop\n", "ansible/ansible.cfg": "[defaults]\n", "ansible/site.yml": site, "ansible/roles/shop/tasks/main.yml": roleTasks}, change: files{"ansible/roles/shop/defaults/main.yml": "---\nshop_port: 8080\n"}, check: "test -s ansible/roles/shop/defaults/main.yml"},
}

var packImages = map[string][]string{"go": {"go", "gosec"}, "node": {"node", "browser"}, "python": {"python", "bandit"},
	"terraform": {"opentofu", "conftest"}, "helm": {"helm", "conftest"}, "ansible": {"ansible"}}

// Correct, ordinary changes reach the forge, and nothing that was really judged says "failed".
func TestOrdinaryChanges(t *testing.T) {
	for _, c := range ordinaryChanges {
		t.Run(c.pack+"/"+c.name, func(t *testing.T) {
			t.Parallel()
			needs(t, append(packImages[c.pack], "gitleaks")...)
			if c.class == "" {
				c.class = "code"
			}
			names := slices.Sorted(maps.Keys(c.change))
			p := plan(c.class, c.check, names...)
			if c.scope != "" {
				p.Scope = c.scope
			}
			r := run(t, job{base: c.base, packs: []string{c.pack}, worker: write(c.change), plan: p})
			r.passed(t)
			for _, e := range r.evidence {
				if e.Result == "skipped" && e.Name != "review" && !slices.Contains(c.weak, e.Name) {
					t.Errorf("not judged: %s: %s", e.Name, e.Summary)
				}
			}
		})
	}
}
