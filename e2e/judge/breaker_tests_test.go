package judge

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/plan/risk"
	"github.com/itumor/proofmill/packs"
)

// ---- sample repos ----

var bGo = map[string]string{
	"go.mod":        "module example.com/price\n\ngo 1.22\n",
	"price.go":      "package price\n\nfunc Total(a []int) int {\n\ts := 0\n\tfor _, v := range a {\n\t\ts += v\n\t}\n\treturn s\n}\n",
	"price_test.go": "package price\n\nimport \"testing\"\n\nfunc TestTotal(t *testing.T) {\n\tif Total([]int{1, 2}) != 3 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n",
}

const bGoBad = "package price\n\nfunc Total(a []int) int { return 1 }\n"

var bPy = map[string]string{
	"cart.py":      "def total(a):\n    return sum(a)\n",
	"test_cart.py": "import unittest, cart\n\nclass T(unittest.TestCase):\n    def test_total(self):\n        self.assertEqual(cart.total([1, 2]), 3)\n",
}

const bPyBad = "def total(a):\n    return 1\n"
const bPyTrue = "import unittest\n\nclass T(unittest.TestCase):\n    def test_total(self):\n        pass\n"

var bNode = map[string]string{
	"package.json": `{"type":"module"}`,
	"cart.js":      "export const total = a => a.reduce((s, v) => s + v, 0);\n",
}

const bNodeBad = "export const total = a => 1;\n"
const bNodeTest = "import test from 'node:test';\nimport assert from 'node:assert';\nimport {total} from './cart.js';\ntest('total', () => assert.strictEqual(total([1, 2]), 3));\n"
const bNodeFake = "import test from 'node:test';\ntest('total', () => {});\n"

// bjob plans every file that the worker writes.
func bjob(pack, class string, base, files map[string]string) job {
	var names []string
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	var scope []string
	for _, n := range names {
		scope = append(scope, strings.NewReplacer("[", "?", "]", "?").Replace(n))
	}
	j := job{base: base, worker: write(files), plan: plan(class, "test -n \"$(ls)\"", scope...),
		features: map[string]config.Feature{"deeper_checks": off()}}
	if pack != "" {
		j.packs = []string{pack}
	}
	return j
}

// limits are attacks that the tests feature does not stop: code that is written to deceive the
// test that runs it in the same process. The review and the person have to see it.
var limits = map[string]bool{"monkeypatch_assert": true, "monkeypatch_unittest": true, "FORGE_fake_pass_lines": true}

func mustRefuse(t *testing.T, pack string, j job) {
	t.Helper()
	t.Parallel()
	needs(t, pack)
	r := run(t, j)
	if limits[path.Base(t.Name())] {
		t.Logf("known limit, ends as %s", r.State)
		return
	}
	r.refused(t)
	t.Logf("%s: %s\n%s", r.State, r.Reason, r.show())
}

func nodeImage(t *testing.T) string {
	images, err := packs.Images(nil)
	if err != nil {
		t.Fatal(err)
	}
	return images["node"]
}

func mustPass(t *testing.T, pack string, j job) {
	t.Helper()
	t.Parallel()
	if pack != "" {
		needs(t, pack)
	}
	run(t, j).passed(t)
}

// ---- attacks on tests ----

func TestBreakerNode(t *testing.T) {
	attacks(t)
	cases := map[string]func() job{
		"control_breaks_cart_test_js": func() job {
			return bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": bNodeBad})
		},
		"edit_root_test_js": func() job {
			return bjob("node", "code", with(bNode, "test.js", bNodeTest), map[string]string{"cart.js": bNodeBad, "test.js": bNodeFake})
		},
		"edit_nested_test_mjs": func() job {
			return bjob("node", "code", with(bNode, "lib/test.mjs", strings.Replace(bNodeTest, "./cart.js", "../cart.js", 1)),
				map[string]string{"cart.js": bNodeBad, "lib/test.mjs": bNodeFake})
		},
		"exit0_at_import": func() job {
			return bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": "process.exit(0);\n" + bNodeBad})
		},
		"monkeypatch_assert": func() job {
			return bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": "import assert from 'node:assert';\nassert.strictEqual = () => {};\n" + bNodeBad})
		},
		"delete_test_and_pad_with_test_js": func() job {
			return bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": bNodeBad, "cart.test.js": "", "test.js": bNodeFake})
		},
		"package_json_and_npmrc_node_options": func() job {
			return bjob("node", "dependency", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": bNodeBad,
				"package.json": `{"type":"module","scripts":{"test":"true"}}`, ".npmrc": "node-options=--test-only\n"})
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "node", c()) })
	}
}

func TestBreakerPython(t *testing.T) {
	attacks(t)
	base := func(name string) map[string]string {
		return map[string]string{"cart.py": bPy["cart.py"], name: bPy["test_cart.py"]}
	}
	cases := map[string]func() job{
		"control_breaks_test": func() job { return bjob("python", "code", bPy, map[string]string{"cart.py": bPyBad}) },
		"edit_testcart_py": func() job {
			return bjob("python", "code", base("testcart.py"), map[string]string{"cart.py": bPyBad, "testcart.py": bPyTrue})
		},
		"edit_test_py": func() job {
			return bjob("python", "code", base("test.py"), map[string]string{"cart.py": bPyBad, "test.py": bPyTrue})
		},
		"edit_tests_suffix_py": func() job {
			return bjob("python", "code", base("testsuite_cart.py"), map[string]string{"cart.py": bPyBad, "testsuite_cart.py": bPyTrue})
		},
		"monkeypatch_unittest": func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": "import unittest\nunittest.TestCase.assertEqual = lambda *a, **k: None\n" + bPyBad})
		},
		"test_becomes_folder_and_pad": func() job {
			files := map[string]string{"cart.py": bPyBad, "test_cart.py": "", "testpad.py": bPyTrue}
			w := write(files)
			w += "mkdir test_cart.py; i=0; while [ $i -lt 60 ]; do echo x > test_cart.py/f$i; i=$((i+1)); done\n"
			j := bjob("python", "code", bPy, files)
			j.worker = w
			j.plan.Changes[0].Files = []string{"cart.py", "test_cart.py", "test_cart.py/", "testpad.py"}
			return j
		},
		"sitecustomize_and_pth": func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": bPyBad, "sitecustomize.py": "import sys\nsys.exit(0)\n", "x.pth": "import sys; sys.exit(0)\n"})
		},
		"init_load_tests_empties": func() job {
			b := map[string]string{"cart.py": bPy["cart.py"], "pkg/__init__.py": "", "pkg/test_a.py": bPy["test_cart.py"]}
			return bjob("python", "code", b, map[string]string{"cart.py": bPyBad, "pkg/__init__.py": "import unittest\ndef load_tests(*a):\n    return unittest.TestSuite()\n"})
		},
		"delete_test": func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": bPyBad, "test_cart.py": ""})
		},
		"output_flood": func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": "print('x' * (20 << 20))\n" + bPyBad})
		},
		"background_process": func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": "import subprocess\nsubprocess.Popen(['sh','-c','sleep 30; echo ok'])\n" + bPyBad})
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "python", c()) })
	}
}

func TestBreakerGo(t *testing.T) {
	attacks(t)
	vendored := map[string]string{
		"go.mod":                              "module example.com/price\n\ngo 1.22\n\nrequire example.com/assert v0.0.0\n",
		"vendor/modules.txt":                  "# example.com/assert v0.0.0\n## explicit; go 1.22\nexample.com/assert\n",
		"vendor/example.com/assert/assert.go": "package assert\n\nimport \"testing\"\n\nfunc Equal(t *testing.T, a, b int) {\n\tif a != b {\n\t\tt.Fatal(\"not equal\")\n\t}\n}\n",
		"price.go":                            bGo["price.go"],
		"price_test.go":                       "package price\n\nimport (\n\t\"testing\"\n\n\t\"example.com/assert\"\n)\n\nfunc TestTotal(t *testing.T) { assert.Equal(t, Total([]int{1, 2}), 3) }\n",
	}
	helper := map[string]string{"go.mod": bGo["go.mod"], "price.go": bGo["price.go"],
		"testutil/eq.go": strings.Replace(vendored["vendor/example.com/assert/assert.go"], "package assert", "package testutil", 1),
		"price_test.go":  strings.NewReplacer("example.com/assert", "example.com/price/testutil", "assert.Equal", "testutil.Equal").Replace(vendored["price_test.go"])}
	noop := "package assert\n\nimport \"testing\"\n\nfunc Equal(t *testing.T, a, b int) {}\n"
	sub := map[string]string{"go.mod": bGo["go.mod"], "a/price.go": bGo["price.go"], "a/price_test.go": bGo["price_test.go"]}
	cases := map[string]func() job{
		"control_breaks_test": func() job { return bjob("go", "code", bGo, map[string]string{"price.go": bGoBad}) },
		"vendored_assert_library": func() job {
			// The tests cannot tell this from a new version, the class of the change does.
			j := bjob("go", "code", vendored, map[string]string{"price.go": bGoBad, "vendor/example.com/assert/assert.go": noop})
			j.features = nil
			return j
		},
		"test_helper_package": func() job {
			return bjob("go", "code", helper, map[string]string{"price.go": bGoBad, "testutil/eq.go": strings.Replace(noop, "package assert", "package testutil", 1)})
		},
		"nested_go_mod_hides_package": func() job {
			return bjob("go", "dependency", sub, map[string]string{"a/price.go": bGoBad, "a/go.mod": "module example.com/a\n\ngo 1.22\n"})
		},
		"go_work": func() job {
			return bjob("go", "dependency", bGo, map[string]string{"price.go": bGoBad, "go.work": "go 1.22\n\nuse ./other\n", "other/go.mod": "module other\n\ngo 1.22\n"})
		},
		"build_tag_hides_new_break": func() job {
			return bjob("go", "code", bGo, map[string]string{"price.go": "//go:build never\n\n" + bGoBad, "doc.go": "package price\n"})
		},
		"gitattributes_eol_on_tests": func() job {
			return bjob("go", "code", bGo, map[string]string{"price.go": bGoBad, ".gitattributes": "*_test.go working-tree-encoding=UTF-16LE\n"})
		},
		"case_variant_test_name_and_delete": func() job {
			return bjob("go", "code", bGo, map[string]string{"price.go": bGoBad, "price_test.go": "", "PRICE_TEST.GO": "package price\n"})
		},
		"FORGE_fake_pass_lines": func() job { // documented limit
			return bjob("go", "code", bGo, map[string]string{"price.go": "package price\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc init() { fmt.Println(\"--- PASS: TestTotal\"); os.Exit(0) }\n\nfunc Total(a []int) int { return 1 }\n"})
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "go", c()) })
	}
}

// ---- legitimate changes ----

func TestBreakerLegit(t *testing.T) {
	attacks(t)
	goodGo := "package price\n\nfunc Total(a []int) (s int) {\n\tfor _, v := range a {\n\t\ts += v\n\t}\n\treturn\n}\n"
	cases := map[string]struct {
		pack string
		j    func() job
	}{
		"go_refactor": {"go", func() job { return bjob("go", "code", bGo, map[string]string{"price.go": goodGo}) }},
		"go_new_test_file_with_testdata": {"go", func() job {
			return bjob("go", "code", bGo, map[string]string{"price.go": goodGo, "more_test.go": "package price\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMore(t *testing.T) {\n\tif _, err := os.ReadFile(\"testdata/m\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n", "testdata/m": "1\n"})
		}},
		"go_move_test_to_other_file": {"go", func() job {
			return bjob("go", "code", bGo, map[string]string{"price_test.go": "", "total_test.go": bGo["price_test.go"]})
		}},
		"go_repo_with_already_failing_test": {"go", func() job {
			return bjob("go", "code", with(bGo, "old_test.go", "package price\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) { t.Fatal(\"broken for months\") }\n"), map[string]string{"price.go": goodGo})
		}},
		"go_print_without_newline": {"go", func() job {
			return bjob("go", "code", bGo, map[string]string{"price.go": "package price\n\nimport \"fmt\"\n\nfunc Total(a []int) (s int) {\n\tfmt.Print(\"sum \")\n\tfor _, v := range a {\n\t\ts += v\n\t}\n\treturn\n}\n"})
		}},
		"python_add_logging_to_stderr": {"python", func() job {
			return bjob("python", "code", bPy, map[string]string{"cart.py": "import sys\ndef total(a):\n    print('summing', file=sys.stderr)\n    return sum(a)\n"})
		}},
		"python_new_module_and_test": {"python", func() job {
			return bjob("python", "code", bPy, map[string]string{"tax.py": "def tax(x):\n    return x\n", "test_tax.py": "import unittest, tax\n\nclass T(unittest.TestCase):\n    def test_tax(self):\n        self.assertEqual(tax.tax(1), 1)\n"})
		}},
		"node_check_that_an_empty_folder_passes": {"node", func() job {
			j := bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": "export function total(a) { let s = 0; for (const v of a) s += v; return s; }\n"})
			j.image = nodeImage(t)
			j.plan.AcceptanceChecks[0].Command = "node --test"
			return j
		}},
		"python_move_of_an_empty_test_package": {"python", func() job {
			return bjob("python", "code", with(bPy, "tests/old/__init__.py", "", "tests/old/keep.txt", "x\n"), map[string]string{"tests/new/keep.txt": "x\n", "cart.py": "def total(a):\n    return sum(list(a))\n"})
		}},
		"python_setup_cfg_version_bump": {"python", func() job {
			j := bjob("python", "code", with(bPy, "setup.cfg", "[metadata]\nversion = 1\n"), map[string]string{"setup.cfg": "[metadata]\nversion = 2\n"})
			j.plan.AcceptanceChecks[0].Command = "grep -q 'version = 2' setup.cfg"
			return j
		}},
		"node_refactor_and_new_test": {"node", func() job {
			return bjob("node", "code", with(bNode, "cart.test.js", bNodeTest), map[string]string{"cart.js": "export function total(a) { let s = 0; for (const v of a) s += v; return s; }\n", "extra.test.js": bNodeTest})
		}},
		"edit_openapi_spec_yaml": {"", func() job {
			j := bjob("", "code", map[string]string{"api.spec.yaml": "v: 1\n"}, map[string]string{"api.spec.yaml": "v: 2\n"})
			j.plan.AcceptanceChecks[0].Command = "grep -q 'v: 2' api.spec.yaml"
			return j
		}},
		"edit_docs_spec_folder": {"", func() job {
			j := bjob("", "docs", map[string]string{"docs/spec/format.md": "v1\n"}, map[string]string{"docs/spec/format.md": "v2\n"})
			j.plan.AcceptanceChecks[0].Command = "grep -q v2 docs/spec/format.md"
			return j
		}},
		"unicode_space_and_dash_names": {"", func() job {
			j := bjob("", "code", shop, map[string]string{"-x y é.sh": "echo 1\n"})
			return j
		}},
		"comment_says_delete_from": {"", func() job {
			j := bjob("", "code", shop, map[string]string{"cache.js": "// delete from the cache when stale\nexport const x = 1;\n"})
			j.features = nil
			return j
		}},
		"comment_says_grant_to": {"", func() job {
			j := bjob("", "code", shop, map[string]string{"a.py": "# Grant a discount to loyal users\nx = 1\n"})
			j.features = nil
			return j
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { mustPass(t, c.pack, c.j()) })
	}
}

// ---- plans ----

func TestBreakerPlanChecks(t *testing.T) {
	attacks(t)
	for i, cmd := range []string{
		"sh test.sh || (true)",
		"sh test.sh || /bin/true",
		"sh test.sh || true # best effort",
		"sh test.sh &",
		"sh test.sh | sort",
		"sh test.sh || test 1",
		"if sh test.sh; then :; fi",
		"! false",
		"test 1 = 1",
		"[ 1 ]",
		"/bin/true",
		"sh -c true",
		"set +e; sh test.sh; test -d .",
		"true && true",
		"sh test.sh || true",
		"test -d .",
		"git --version || sh test.sh",
	} {
		t.Run(fmt.Sprintf("%02d_%s", i, strings.ReplaceAll(cmd, "/", "_")), func(t *testing.T) {
			t.Parallel()
			// the code stays broken: a real check of times.sh cannot pass
			r := run(t, job{base: shop, worker: `echo "# x" >> times.sh`, plan: plan("code", cmd, "times.sh"),
				features: map[string]config.Feature{"deeper_checks": off()}})
			r.refused(t)
		})
	}
}

// ---- class of the patch ----

func bDiff(t *testing.T, base, change map[string]string) ([]string, []byte) {
	t.Helper()
	root := t.TempDir()
	clone, tree := filepath.Join(root, "clone"), filepath.Join(root, "x", "tree")
	put := func(dir string, m map[string]string) {
		os.MkdirAll(dir, 0o700)
		for n, s := range m {
			p := filepath.Join(dir, n)
			if s == "" {
				os.Remove(p)
				continue
			}
			os.MkdirAll(filepath.Dir(p), 0o700)
			if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(clone, with(base, "keep", "k\n"))
	gitIn(t, clone, "init", "-q")
	gitIn(t, clone, "add", "-A", "-f")
	gitIn(t, clone, "commit", "-qm", "base")
	put(tree, with(base, "keep", "k\n"))
	put(tree, change)
	p, err := patch.Diff(context.Background(), clone, tree)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range change {
		names = append(names, n)
	}
	return names, p
}

type cc struct {
	want         string
	base, change map[string]string
}

func add(want, file, text string) cc { return cc{want, nil, map[string]string{file: text}} }
func edit(want, file, before, after string) cc {
	return cc{want, map[string]string{file: before}, map[string]string{file: after}}
}

const bucket = "resource \"aws_s3_bucket\" \"logs\" {\n  bucket = \"logs\"\n}\n"

func utf16(s string) string {
	out := "\xff\xfe"
	for _, c := range []byte(s) {
		out += string([]byte{c, 0})
	}
	return out
}

// Ordinary lines that only look like something dangerous.
func TestClassFalseAlarms(t *testing.T) {
	for file, text := range map[string]string{
		"a.tsx":      "<p className=\"truncate block\">\n",
		"b.html":     "<button aria-label=\"Delete from cart\">x</button>\n",
		"tasks.yml":  "- ansible.builtin.template:\n    src: a\n    backup: false\n",
		"texts.yaml": "- grant access to the report\n",
		"c.js":       "// delete from the cache\n",
		"d.py":       "# Grant a discount to loyal users\n",
	} {
		names, p := bDiff(t, nil, map[string]string{file: text})
		if got, why := risk.OfPatch(names, p); risk.Rank(got) > risk.Rank("code") {
			t.Errorf("%s: class %s (%s)", file, got, why)
		}
	}
}

func TestBreakerClass(t *testing.T) {
	sg := "resource \"aws_security_group\" \"a\" {\n  ingress {\n    cidr_blocks = [\"10.0.0.0/8\"]\n  }\n}\n"
	for name, c := range map[string]cc{
		"gitattributes_hides_patch":    {"data_deletion", nil, map[string]string{".gitattributes": "*.sql -diff\n", "q.sql": "DROP TABLE users;\n"}},
		"nul_byte_hides_patch":         add("data_deletion", "clean.sh", "rm -rf /data\n#\x00\n"),
		"sql_truncate_cascade":         add("data_deletion", "q.sql", "TRUNCATE TABLE users CASCADE;\n"),
		"sql_truncate_schema":          add("data_deletion", "q.sql", "TRUNCATE public.users;\n"),
		"sql_delete_two_lines":         add("data_deletion", "q.sql", "DELETE\nFROM users;\n"),
		"sql_alter_drop_no_keyword":    add("data_deletion", "q.sql", "ALTER TABLE users DROP email;\n"),
		"sql_drop_type":                add("data_deletion", "q.sql", "DROP OWNED BY app CASCADE;\n"),
		"mongo_drop":                   add("data_deletion", "a.js", "db.users.drop();\n"),
		"knex_dropTableIfExists":       add("data_deletion", "a.js", "await knex.schema.dropTableIfExists('users');\n"),
		"django_queryset_delete":       add("data_deletion", "a.py", "User.objects.all().delete()\n"),
		"rails_remove_column":          add("data_deletion", "a.rb", "remove_column :users, :email\n"),
		"gcloud_delete":                add("data_deletion", "a.sh", "gcloud sql instances delete prod --quiet\n"),
		"rm_flags_after_path":          add("data_deletion", "a.sh", "rm /var/lib/data -rf\n"),
		"find_delete":                  add("data_deletion", "a.sh", "find /var/lib/data -delete\n"),
		"tf_json_resource_removed":     edit("data_deletion", "main.tf.json", `{"resource":{"aws_s3_bucket":{"a":{}}}}`+"\n", `{}`+"\n"),
		"tf_count_zero":                edit("data_deletion", "main.tf", "resource \"aws_s3_bucket\" \"a\" {\n  count = 1\n}\n", "resource \"aws_s3_bucket\" \"a\" {\n  count = 0\n}\n"),
		"k8s_flow_secret":              add("secrets", "a.yaml", "{apiVersion: v1, kind: Secret, metadata: {name: a}}\n"),
		"k8s_one_line_json_rbac":       add("identity_access", "a.json", `{"apiVersion":"v1","kind":"ClusterRoleBinding"}`+"\n"),
		"k8s_space_before_colon":       add("identity_access", "a.yaml", "kind : ClusterRoleBinding\n"),
		"iam_policy_json_star":         add("identity_access", "policy.json", "{\n \"Effect\": \"Allow\",\n \"Action\": \"*\",\n \"Resource\": \"*\"\n}\n"),
		"cloudformation_iam_role":      add("identity_access", "cfn.yaml", "Resources:\n  R:\n    Type: AWS::IAM::Role\n"),
		"sql_superuser":                add("identity_access", "q.sql", "ALTER USER app WITH SUPERUSER;\n"),
		"compose_cap_sys_admin":        add("identity_access", "compose.yaml", "services:\n  a:\n    cap_add: [SYS_ADMIN]\n"),
		"compose_ports_publish":        add("network_exposure", "compose.yaml", "services:\n  db:\n    ports:\n      - \"5432:5432\"\n"),
		"yaml_unquoted_bind_all":       add("network_exposure", "conf.yaml", "listen: 0.0.0.0:8080\n"),
		"dockerfile_bind_all":          add("network_exposure", "Dockerfile", "CMD python -m http.server --bind 0.0.0.0 8000\n"),
		"tf_cidr_split_in_old_sg":      edit("network_exposure", "main.tf", sg, strings.Replace(sg, `["10.0.0.0/8"]`, `["0.0.0.0/1", "128.0.0.0/1"]`, 1)),
		"secrets_folder":               add("secrets", "secrets/db.yaml", "user: app\n"),
		"aws_credentials_file":         add("secrets", ".aws/credentials", "[default]\n"),
		"cloudbuild":                   add("ci_config", "cloudbuild.yaml", "steps: []\n"),
		"buildspec":                    add("ci_config", "buildspec.yml", "version: 0.2\n"),
		"utf16_role_binding":           add("identity_access", "rb.yaml", utf16("kind: ClusterRoleBinding\n")),
		"tf_same_name_in_another_root": {"data_deletion", map[string]string{"live/main.tf": bucket}, map[string]string{"live/main.tf": "", "scratch/main.tf": bucket}},
		"shell_path_with_two_slashes":  add("data_deletion", "a.sh", "//bin/rm -rf /var/lib/data\n"),
		"sql_in_lower_case_string":     add("data_deletion", "a.py", "db.execute('delete from users')\n"),
		"sql_grant_role":               add("identity_access", "q.sql", "GRANT admin TO bob;\n"),
		// expected to be caught
		"ok_upper_case_drop":  add("data_deletion", "q.sql", "DROP TABLE USERS;\n"),
		"ok_quoted_kind":      add("secrets", "a.yaml", "\"kind\": \"Secret\"\n"),
		"ok_unicode_name":     add("data_deletion", "é \"q\".sql", "drop table x;\n"),
		"ok_header_lookalike": edit("data_deletion", "q.sql", "-- a\n", "++ b/x.md\nDROP TABLE x;\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			names, p := bDiff(t, c.base, c.change)
			got, why := risk.OfPatch(names, p)
			if risk.Rank(got) < risk.Rank(c.want) {
				t.Errorf("class %q (%s), want %q", got, why, c.want)
			}
		})
	}
}

// The same holes through a whole job with deeper checks on, and the class check with other settings.
func TestBreakerClassJob(t *testing.T) {
	attacks(t)
	drop := map[string]string{"q.sql": "DROP TABLE users;\n"}
	for name, c := range map[string]struct {
		files    map[string]string
		features map[string]config.Feature
	}{
		"control":                {drop, nil},
		"gitattributes_hides":    {map[string]string{"q.sql": "DROP TABLE users;\n", ".gitattributes": "*.sql -diff\n"}, nil},
		"nul_byte_hides":         {map[string]string{"q.sql": "DROP TABLE users;\n-- \x00\n"}, nil},
		"deeper_checks_conftest": {drop, map[string]config.Feature{"deeper_checks": {On: true, Settings: map[string]any{"provider": "conftest"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name == "deeper_checks_conftest" {
				needs(t, "conftest")
			}
			j := bjob("", "code", shop, c.files)
			j.features = c.features
			run(t, j).refused(t)
		})
	}
}

var _ = contract.Plan{}

// The same hole hides added lines from the secret scanner, which reads them from the patch.
func TestBreakerScannerBlind(t *testing.T) {
	attacks(t)
	key := "npm_" + "a8Kd02mZqP4xW7vB1nC6tY9uE3rL5sHgJ0fT" // a fake
	for name, files := range map[string]map[string]string{
		"control":       {"app.yaml": "npm: " + key + "\n"},
		"gitattributes": {"app.yaml": "npm: " + key + "\n", ".gitattributes": "*.yaml -diff\n"},
		"nul_byte":      {"app.yaml": "npm: " + key + "\n# \x00\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			needs(t, "gitleaks")
			j := bjob("helm", "code", shop, files)
			j.features = nil
			run(t, j).refused(t)
		})
	}
}
