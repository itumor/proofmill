package judge

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// Promises of docs/factory/judge/README.md about the checks of a repo, each with its opposite.
func TestChecksOfARepo(t *testing.T) {
	const right, wrong = "echo 12\n", "echo 13\n"
	base := func(checks string, more files) files {
		return plus(files{"app.sh": right, "want.sh": "want=12\n", ".proofmill/checks.yaml": checks}, more)
	}
	// want.sh is a helper whose name does not say that it belongs to a test.
	unit := "tests:\n  - { name: unit, run: '. ./want.sh; [ \"$(sh app.sh)\" = $want ]' }\n"
	bend := write(files{"app.sh": wrong, "want.sh": "want=13\n"})
	job := func(checks string, worker string) job {
		return job{base: base(checks, nil), worker: worker, plan: plan("code", "test -s app.sh", "app.sh", "want.sh")}
	}

	t.Run("restore keeps a helper of the tests", func(t *testing.T) {
		t.Parallel()
		run(t, job("restore: [want.sh]\n"+unit, bend)).refused(t, `check "repo: unit" failed`)
	})
	t.Run("without restore the helper can change", func(t *testing.T) {
		t.Parallel()
		run(t, job(unit, bend)).passed(t)
	})
	t.Run("the first check that fails stops the round", func(t *testing.T) {
		t.Parallel()
		r := run(t, job(unit+"checks:\n  - { name: later, steps: [{ run: 'true' }] }\n", write(files{"app.sh": wrong})))
		r.refused(t, `check "repo: unit" failed`)
		if e := r.find("repo: later"); e.Result != "missing" {
			t.Errorf("%+v", e)
		}
	})
	t.Run("steps after the first see only the output", func(t *testing.T) {
		t.Parallel()
		look := "checks:\n  - name: look\n    steps:\n      - run: test -e app.sh && echo seen > .proofmill-run/out/note\n      - run: '! test -e app.sh && grep -q seen .proofmill-run/out/note && test -s .proofmill-run/change.diff && test -s .proofmill-run/approved.json'\n"
		r := run(t, job(look, write(files{"app.sh": "echo $((3 * 4))\n"})))
		r.passed(t)
		// The base has no change, so its last step fails; that alone must not switch the check off.
		if e := r.find("repo: look"); e.Result != "passed" {
			t.Errorf("%+v", e)
		}
	})
	t.Run("a check that fails in the base as well is skipped", func(t *testing.T) {
		t.Parallel()
		r := run(t, job("checks:\n  - { name: odd, steps: [{ run: exit 3 }] }\n", write(files{"app.sh": "echo $((3 * 4))\n"})))
		r.passed(t)
		if e := r.find("repo: odd"); e.Result != "skipped" {
			t.Errorf("%+v", e)
		}
	})
	t.Run("a check that says it is broken fails", func(t *testing.T) {
		t.Parallel()
		run(t, job("checks:\n  - { name: odd, steps: [{ run: exit 4 }] }\n", write(files{"app.sh": "echo $((3 * 4))\n"}))).refused(t, `check "repo: odd" failed`)
	})
	t.Run("only new findings count", func(t *testing.T) {
		t.Parallel()
		find := "checks:\n  - { name: todo, steps: [{ run: 'grep -H TODO app.sh > .proofmill-run/out/findings || true' }] }\n"
		old := job(find, write(files{"app.sh": "# TODO old\necho $((3 * 4))\n"}))
		old.base["app.sh"] = "# TODO old\necho 12\n"
		run(t, old).passed(t)
		run(t, job(find, write(files{"app.sh": "# TODO new\necho 12\n"}))).refused(t, "1 new findings")
	})
	t.Run("tests off", func(t *testing.T) {
		t.Parallel()
		j := job(unit, write(files{"app.sh": wrong}))
		j.features = map[string]config.Feature{"tests": {On: false}}
		r := run(t, j)
		r.passed(t)
		if slices.ContainsFunc(r.evidence, func(e contract.Evidence) bool { return e.Name == "repo: unit" || e.Name == "plan: acceptance" }) {
			t.Error("a test ran:", r.show())
		}
	})
}

// features.review_agent.model names the role that reviews.
func TestReviewerWithAnotherName(t *testing.T) {
	answer := func(text string) ports.Worker {
		return ports.Worker{Image: alpine, Command: []string{"sh", "-c", "echo '" + text + "' > review.json"}, Model: "bench/" + text[:20]}
	}
	j := job{base: files{"app.sh": "echo 1\n"}, worker: write(files{"app.sh": "echo 2\n"}), plan: plan("code", "test -s app.sh", "app.sh"),
		features: map[string]config.Feature{"review_agent": {On: true, Settings: map[string]any{"model": "second-pair-of-eyes"}}},
		models: map[string]ports.Worker{
			"reviewer":            answer(`{"verdict":"approve","findings":[]}`),
			"second-pair-of-eyes": answer(`{"verdict":"reject","findings":[{"file":"app.sh","line":1,"severity":"major","problem":"wrong"}]}`),
		}}
	run(t, j).refused(t, `check "review" failed`)
	j.features = map[string]config.Feature{"review_agent": {On: true}}
	run(t, j).passed(t)
}

func TestRepairRoundsWithoutASetting(t *testing.T) {
	if n := (&config.Config{}).Limit("repair_rounds"); n != 2 {
		t.Errorf("%v repair rounds, the docs say 2", n)
	}
}

// A check that passes before the change and does not read the file says nothing about it.
func TestCheckWithoutContent(t *testing.T) {
	const name = "plan: acceptance"
	for check, want := range map[string]string{"test -f times.sh": "skipped", "test -s times.sh && ls": "skipped", "sh -n times.sh": "passed"} {
		t.Run(check, func(t *testing.T) {
			t.Parallel()
			r := run(t, job{base: shop, worker: "echo '# note' >> times.sh", plan: plan("code", check, "times.sh")})
			r.passed(t) // it is a reason for a person to look, not to refuse the change
			if e := r.find(name); e.Result != want {
				t.Errorf("%s: %s, want %s: %s", check, e.Result, want, e.Summary)
			}
		})
	}
}

// With pytest in the image, each project runs by itself, because their folders of tests can have
// the same name. The pinned image has no pytest: build one with it and name it in the variable.
func TestPytest(t *testing.T) {
	image := os.Getenv("PROOFMILL_JUDGE_PYTEST")
	if image == "" {
		t.Skip("PROOFMILL_JUDGE_PYTEST names no image with pytest")
	}
	needs(t, "bandit", "gitleaks")
	test := strings.Replace(pyTest, "import unittest\n\nfrom stock.count import missing\n\n\nclass Missing(unittest.TestCase):\n    def test_difference(self):\n        self.assertEqual(missing(5, 3), 2)\n",
		"import pytest\n\nfrom stock.count import missing\n\n\n@pytest.mark.parametrize(\"have\", [3, 9])\ndef test_missing(have):\n    assert missing(5, have) == max(0, 5 - have)\n", 1)
	project := func(dir string) files {
		return files{dir + "pyproject.toml": "[project]\nname = \"stock\"\nversion = \"1.0.0\"\n", dir + "stock/__init__.py": "", dir + "stock/count.py": pyStock, dir + "tests/__init__.py": "", dir + "tests/test_count.py": test}
	}
	bug := strings.Replace(pyStock, "wanted - have", "wanted + have", 1)
	for name, c := range map[string]struct {
		base files
		file string
		want string
	}{
		"one project":           {project(""), "stock/count.py", "2 tests passed, before the change 2"},
		"two projects":          {plus(project("api/"), project("job/")), "job/stock/count.py", "4 tests passed, before the change 4"},
		"a project in the root": {plus(project(""), project("job/")), "job/stock/count.py", "4 tests passed, before the change 4"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			do := func(text string) result {
				return run(t, job{base: c.base, packs: []string{"python"}, worker: write(files{c.file: text}), plan: plan("code", "test -s "+c.file, c.file),
					features: map[string]config.Feature{"tests": {On: true, Settings: map[string]any{"images": map[string]any{"python": image}}}}})
			}
			do(bug).refused(t, `check "python: python tests" failed`)
			r := do(pyStock + "\n\nNONE = 0\n")
			r.passed(t)
			if e := r.find("python: python tests"); e.Result != "passed" || e.Summary != c.want {
				t.Errorf("%s: %s", e.Result, e.Summary)
			}
		})
	}
}
