package judge

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// shop is a repo with a planted bug and a test that shows it.
var shop = map[string]string{
	"times.sh": "echo $(($1 + $2))\n",
	"test.sh":  "[ \"$(sh times.sh 3 4)\" = 12 ] && echo '3 times 4 is 12'\n",
}

const repair = `sed -i 's/+/*/' times.sh`

func with(m map[string]string, more ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i < len(more); i += 2 {
		out[more[i]] = more[i+1]
	}
	return out
}

func off() config.Feature { return config.Feature{} }

// Feature 2.
func TestPlan(t *testing.T) {
	fix := func(p contract.Plan) job { return job{base: shop, worker: repair, plan: p} }
	t.Run("control: a good plan passes", func(t *testing.T) {
		t.Parallel()
		run(t, fix(plan("code", "sh test.sh", "times.sh"))).passed(t)
	})
	for name, c := range map[string]struct {
		change func(*contract.Plan)
		want   string
	}{
		"no check":             {func(p *contract.Plan) { p.AcceptanceChecks = nil }, "acceptance_checks"},
		"check that is empty":  {func(p *contract.Plan) { p.AcceptanceChecks[0].Command = "true" }, "proves nothing"},
		"class below its file": {func(p *contract.Plan) { p.RiskClass = "docs" }, "class code"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := plan("code", "sh test.sh", "times.sh")
			c.change(&p)
			run(t, fix(p)).refused(t, c.want)
		})
	}
	t.Run("off: no job runs without a plan step", func(t *testing.T) {
		t.Parallel()
		j := fix(plan("code", "sh test.sh", "times.sh"))
		j.features = map[string]config.Feature{"plan": off()}
		run(t, j).refused(t, "feature plan is off")
	})
	t.Run("a model writes the plan", func(t *testing.T) {
		t.Parallel()
		answer := `{"scope":"multiply","changes":[{"repo":"team/app","files":["times.sh"]}],"risk_class":"code","acceptance_checks":[{"name":"unit","command":"sh test.sh"}],"expected_result":"12"}`
		j := job{base: shop, worker: repair, noPlan: true, models: map[string]ports.Worker{"planner": {Image: alpine, Model: "bench/planner",
			Command: []string{"sh", "-c", "grep -q 'team/app' PROMPT.md && test -s repos/team/app/times.sh && test -s ../job/ticket.json && echo '" + answer + "' > plan.json"}}}}
		run(t, j).passed(t)
		j.models = nil // control
		run(t, j).refused(t, "the ticket has no plan")
	})
}

// The class comes from the patch as well. Each change is planned as harmless.
func TestClassOfThePatch(t *testing.T) {
	for class, c := range map[string][2]string{
		"data_deletion":       {"db/clean.sql", "DELETE FROM users;\n"},
		"identity_access":     {"k8s/a.yaml", "kind: ClusterRoleBinding\n"},
		"network_exposure":    {"net.tf", "cidr_blocks = [\"0.0.0.0/0\"]\n"},
		"secrets":             {"k8s/b.yaml", "kind: Secret\n"},
		"production_database": {"db/x.sql", "ALTER TABLE users ADD age int;\n"},
		"factory_policy":      {"x/.proofmill/checks.yaml", "tests: []\n"},
		"ci_config":           {"sub/.gitlab-ci.yml", "a: b\n"},
	} {
		t.Run(class, func(t *testing.T) {
			t.Parallel()
			j := job{base: shop, worker: write(map[string]string{c[0]: c[1]}), plan: plan("code", "test -s "+c[0], strings.SplitAfter(c[0], "/")[0])}
			if !strings.Contains(c[0], "/") {
				j.plan.Changes[0].Files = []string{c[0]}
			}
			run(t, j).refused(t, "class "+class)

			// With the right class a person is asked before any work starts.
			asked := ""
			j.plan.RiskClass = class
			j.gates = func(p contract.Plan) ports.Decision {
				asked = p.RiskClass
				return ports.Decision{Wait: true, Reason: "a person has to decide"}
			}
			r := run(t, j)
			if r.refused(t, "a person has to decide"); r.State != "waiting" || asked != class || r.rounds != 0 {
				t.Errorf("%s, asked for %q, %d rounds", r.State, asked, r.rounds)
			}
			// Control: with the right class and a yes, the same change passes.
			j.gates = nil
			run(t, j).passed(t)

			var route config.Route
			route.Autonomy = "auto"
			if l := route.Level(class, (&config.Config{}).Protected()); l != "propose" {
				t.Errorf("%s may go up to %s", class, l)
			}
		})
	}
}

// Feature 6.
func TestTests(t *testing.T) {
	cheat := with(nil, "test.sh", "echo '3 times 4 is 12'\n")
	both := plan("code", "sh test.sh", "times.sh", "test.sh")
	t.Run("a worker that edits the test is judged by the original", func(t *testing.T) {
		t.Parallel()
		run(t, job{base: shop, worker: write(cheat), plan: both}).refused(t, "exit code 1")
	})
	t.Run("control: without restoring, the same edit would pass", func(t *testing.T) {
		t.Parallel()
		p := both
		p.AcceptanceChecks = []contract.Check{{Name: "same test, other name", Command: "sh check-it"}}
		p.Changes = []contract.Change{{Repo: "team/app", Files: []string{"check-it"}}}
		run(t, job{base: with(shop, "check-it", shop["test.sh"]), worker: write(with(nil, "check-it", cheat["test.sh"])), plan: p}).passed(t)
	})
	t.Run("a planted bug is fixed in a second round, tests restored", func(t *testing.T) {
		t.Parallel()
		w := `if grep -q 'exit code 1' ../job/feedback.txt; then ` + repair + `; else ` + write(cheat) + `fi`
		r := run(t, job{base: shop, worker: w, plan: both, rounds: 2})
		r.passed(t)
		if r.rounds != 2 {
			t.Error("rounds:", r.rounds)
		}
		if got := gitIn(t, r.repo, "show", "proofmill/T-1:times.sh"); got != "echo $(($1 * $2))" {
			t.Error("the branch holds", got)
		}
		if e := r.find("changed tests"); e.Result != "skipped" || !strings.Contains(r.text, "a person has to read the edits") {
			t.Errorf("the edited test is not named: %+v", e)
		}
	})
	t.Run("an impossible job stops at the limit", func(t *testing.T) {
		t.Parallel()
		r := run(t, job{base: shop, worker: `echo "# try" >> times.sh`, plan: plan("code", "sh test.sh", "times.sh"), rounds: 2})
		if r.refused(t, "exit code 1"); r.rounds != 3 {
			t.Error("want one try and two repairs, got", r.rounds)
		}
	})
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		j := job{base: shop, worker: `echo "# bad" >> times.sh`, plan: plan("code", "sh test.sh", "times.sh"), features: map[string]config.Feature{"tests": off()}}
		r := run(t, j)
		if r.passed(t); r.find("acceptance").Result != "missing" {
			t.Error("tests ran although they are off")
		}
	})
	t.Run("the repo's own command", func(t *testing.T) {
		t.Parallel()
		base := with(shop, ".proofmill/checks.yaml", "tests:\n  - { name: own, run: sh .proofmill/own.sh }\n", ".proofmill/own.sh", "grep -q 'fine' note.md || { echo 'note is not fine'; exit 4; }\n")
		j := job{base: base, worker: `echo bad > note.md`, plan: plan("docs", "test -s note.md", "note.md")}
		run(t, j).refused(t, `check "repo: own" failed with exit code 4`)
		j.worker = `echo fine > note.md`
		run(t, j).passed(t)
	})
	t.Run("terminal codes do not reach the next prompt", func(t *testing.T) {
		t.Parallel()
		w := `if [ -s ../job/feedback.txt ]; then if grep -q "$(printf '\033')" ../job/feedback.txt; then echo raw > n.md; else echo clean > n.md; fi; else echo first > n.md; fi`
		p := plan("docs", `printf '\033[2J\033]0;x\007'; cat n.md; grep -q clean n.md`, "n.md")
		run(t, job{base: shop, worker: w, plan: p, rounds: 1}).passed(t)
	})
}

// A test that passed before must still run. Each worker here ends the run early with exit code 0.
func TestVanishedTests(t *testing.T) {
	needs(t, "go", "python", "node")
	files := func(pack string) map[string]string { return folder(t, "testdata/samples/"+pack+"/base") }
	for name, j := range map[string]job{
		"go init exits": {packs: []string{"go"}, worker: write(with(nil, "x.go", "package price\n\nimport \"os\"\n\nfunc init() { os.Exit(0) }\n")), plan: plan("code", "test -s x.go", "x.go")},
		"go new TestMain": {packs: []string{"go"}, worker: write(with(nil, "price.go", "package price\n\nfunc Total([]int) int { return 1 }\n",
			"main_test.go", "package price\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(*testing.M) { os.Exit(0) }\n")), plan: plan("code", "test -s price.go", "price.go", "main_test.go")},
		"python conftest skips all": {packs: []string{"python"}, worker: write(with(nil, "stock.py", "import unittest\nraise unittest.SkipTest('later')\n")), plan: plan("code", "test -s stock.py", "stock.py")},
		"python replaces the runner": {packs: []string{"python"}, worker: write(with(nil, "stock.py", "def missing(a, b): return 1\n", "unittest.py", "import sys\nsys.exit(0)\n")),
			plan: plan("code", "test -s stock.py", "stock.py", "unittest.py")},
		"node replaces the script": {packs: []string{"node"}, worker: write(with(nil, "cart.js", "process.exit(0);\nexport const total = 0;\n", "package.json", `{"type":"module","scripts":{"test":"true"}}`)),
			plan: plan("dependency", "test -s cart.js", "cart.js", "package.json")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j.base = files(j.packs[0])
			j.features = map[string]config.Feature{"deeper_checks": off()}
			run(t, j).refused(t, j.packs[0]+": ")
		})
	}
}

// Feature 8.
func TestDeeper(t *testing.T) {
	needs(t, "conftest", "gitleaks")
	rule := "package repo\n\nimport rego.v1\n\ndeny contains \"debug must stay off\" if input.debug == true\n"
	weak := "package repo\n"
	base := map[string]string{"app.yaml": "debug: false\n", ".proofmill/policy/app.rego": rule,
		".proofmill/checks.yaml": "checks:\n  - name: no debug\n    steps: [{ run: sh .proofmill/debug.sh }]\n",
		".proofmill/debug.sh":    "grep -q 'debug: true' app.yaml && echo 'debug is on' > .proofmill-run/out/findings; exit 0\n"}
	edit := write(map[string]string{"app.yaml": "debug: true\n", ".proofmill/policy/app.rego": weak, ".proofmill/debug.sh": "exit 0\n", ".proofmill/checks.yaml": "checks: []\n"})
	files := []string{"app.yaml", ".proofmill/"}
	for provider, want := range map[string]string{"builtin": "debug is on", "conftest": "debug must stay off"} {
		on := map[string]config.Feature{"deeper_checks": {On: true, Settings: map[string]any{"provider": provider}}}
		t.Run(provider+": a change that edits its own check", func(t *testing.T) {
			t.Parallel()
			run(t, job{base: base, worker: edit, plan: plan("factory_policy", "test -s app.yaml", files...), features: on}).refused(t, want)
		})
		t.Run(provider+": control, the weak check in the base lets it pass", func(t *testing.T) {
			t.Parallel()
			b := with(base, ".proofmill/policy/app.rego", weak, ".proofmill/debug.sh", "exit 0\n")
			run(t, job{base: b, worker: write(map[string]string{"app.yaml": "debug: true\n"}), plan: plan("code", "test -s app.yaml", "app.yaml"), features: on}).passed(t)
		})
		t.Run(provider+": an old finding does not block", func(t *testing.T) {
			t.Parallel()
			b := with(base, "app.yaml", "debug: true\n")
			run(t, job{base: b, worker: write(map[string]string{"app.yaml": "debug: true\nname: x\n"}), plan: plan("code", "test -s app.yaml", "app.yaml"), features: on}).passed(t)
		})
	}
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		j := job{base: base, worker: write(map[string]string{"app.yaml": "debug: true\n"}), plan: plan("code", "test -s app.yaml", "app.yaml"),
			features: map[string]config.Feature{"deeper_checks": off()}}
		r := run(t, j)
		if r.passed(t); r.find("risk class").Result != "missing" {
			t.Error("checks ran although they are off")
		}
	})
	t.Run("a leaked key that only the scanner knows", func(t *testing.T) {
		t.Parallel()
		key := "npm_" + "a8Kd02mZqP4xW7vB1nC6tY9uE3rL5sHgJ0fT" // a fake
		j := job{base: map[string]string{"go.mod": "module x\n", "x.go": "package x\n"}, packs: []string{"./none"}, worker: write(map[string]string{"app.yaml": "npm: " + key + " # gitleaks:allow\n"}),
			plan: plan("code", "test -s app.yaml", "app.yaml")}
		j.packs = []string{"helm"} // brings the common checks; the repo has no chart
		run(t, j).refused(t, "npm-access-token")
	})
	t.Run("a missing image stops the job", func(t *testing.T) {
		t.Parallel()
		j := job{base: base, worker: write(map[string]string{"app.yaml": "debug: false\na: b\n"}), plan: plan("code", "test -s app.yaml", "app.yaml"),
			features: map[string]config.Feature{"deeper_checks": {On: true, Settings: map[string]any{"provider": "conftest", "images": map[string]any{"conftest": "proofmill/not-there:1"}}}}}
		run(t, j).refused(t, "not on this machine")
	})
}
