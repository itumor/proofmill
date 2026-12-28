# Plans, tests, review and deeper checks

What happens to a change before anybody sees it, and how to add your own rules.

## The order

1. **Plan.** A person writes it in the ticket, or the model with the role `planner` does. It names files, risk class, acceptance checks and the expected result.
2. **Tests.** The acceptance checks, then the tests of the packs, then the repo's own tests.
3. **Deeper checks.** Risk class of the patch, policy, infrastructure plan, manifests, browser, security scan.
4. **Review.** Another model reads the ticket and the diff, and nothing else.

The first check that fails stops the round. Its output goes back to the worker until `limits.repair_rounds` is used up.

## Risk classes

From harmless to strict: `docs`, `code`, `dependency`, `ci_config`, `network_exposure`, `identity_access`, `secrets`, `production_database`, `data_deletion`, `factory_policy`. Everything after `dependency` always needs a person.

The factory derives the class from file names and changed lines too. If that class is stricter than the one in a person's plan, the job is refused and the reason names the line; correct the plan. If a model wrote the plan, the stricter class is taken from the planned files, and a patch that goes further is refused.

The rules are patterns ([risk.go](../../../factory/plan/risk/risk.go)). They can miss a change that hides on purpose. They never make a class weaker.

## Settings

```yaml
routes:
  - pack: [go, ./packs/company]   # names, or folders beside factory.yaml
features:
  plan:          { on: true, model: planner }     # role in models; only used when the ticket has no plan
  tests:         { on: true }
  review_agent:  { on: true, model: reviewer }    # must not be the writer's model
  deeper_checks: { on: true, provider: builtin, images: { opentofu: registry.example.com/tofu-with-providers:1 } }
```

- `plan` cannot be off. The other three can.
- Without a model for the review, the review is `skipped`. If `review_agent` is written in `factory.yaml`, the job fails instead.
- `provider: conftest` runs only the repo's rules in `.proofmill/policy`.
- The factory never pulls images. Get them once:

```bash
proofmill packs images | grep -v ^proofmill/ | xargs -n1 docker pull
```

```bash
docker build --target bandit -t proofmill/bandit:1.9.4 packs/images
```

```bash
docker build --target browser -t proofmill/browser:1.66.1 packs/images
```

## What a worker cannot change

- The packs. They are in the program or in the folder beside `factory.yaml`.
- `.proofmill/` in the repo. It is always read from the base commit. A change of it is class `factory_policy` and counts from the next job on.
- Existing test files and the settings of test tools. They are put back before judging. The request names them as `changed tests: skipped`, because a person has to read those edits.
- The number of tests that pass. A test that passed before the change must still pass.

New tests run in a second pass, so they cannot replace the old ones.

Limit: the code under test runs in the same sandbox as its test runner. Code written to deceive can print a false result line by line. The review and the person who merges are there for that.

## Checks of a repo

`.proofmill/checks.yaml` in the repo, on its default branch:

```yaml
restore: [package.json]            # more files that come from the base when tests run
config: [.eslintrc.json]           # settings of tools, from the base in tests and checks
tests:
  - name: unit
    image: node                    # a name from packs/images.yaml or an image; default: the writer's image
    run: npm test
    passed: '^ok '                 # optional, for grep -E: one line for each passed test
checks:
  - name: licence header
    when: ["*.js"]
    steps:
      - run: sh .proofmill/header.sh > .proofmill-run/out/findings
```

Put scripts for checks below `.proofmill/`, where a worker cannot change them.

Patterns: `*.js` is a file name anywhere, `docs/` a folder anywhere, `/docs/` only at the root.

A step fails with an exit code other than 0. A finding is a line in `.proofmill-run/out/findings`, without a line number; only lines that the base does not produce count. Beside `out/` there are `base/` (output of the base), `pack/`, `change.diff`, `added.txt` (new lines) and `files0` (changed files, separated by NUL). Steps after the first see only `.proofmill-run`.

## Packs

A pack is a folder: `pack.yaml` (same form, plus `name` and `when`), `prompts/{plan,write,review}.md` and `skills/<name>/SKILL.md`. Copy one from [packs/](../../../packs) to start.

| Pack | Tests | Deeper checks |
|---|---|---|
| go | `go test` | `go vet`, gosec |
| node | `node --test` | syntax, every HTML page in Chromium, `.proofmill/browser/*.py` |
| python | unittest, or pytest if the image has it | bandit on changed files |
| terraform | `tofu validate` | `tofu plan` against the plan of the base, policy |
| helm | `helm lint --strict` | rendered manifests against those of the base, policy |
| ansible | `ansible-playbook --syntax-check` | ansible-lint, profile basic |
| all of them | | gitleaks on new lines |

Terraform folders are checked with OpenTofu (MPL-2.0), because Terraform itself is under the BUSL. There is no command that applies or destroys. The sandbox has no network, so providers other than the built-in one must be in the image: build one with `tofu providers mirror` and name it under `images`.

## Measure a reviewer

```bash
proofmill review-score e2e/judge/testdata/review
```

20 changes, 10 with one planted defect. It asks the model with the role `reviewer` and fails below 8 found defects or above 2 false alarms. A defect counts only if a finding points to its place.

## Test it

```bash
go test ./packs ./factory/plan/... ./factory/checks ./e2e/judge
```

`PROOFMILL_JUDGE_IMAGES=required` makes a missing image a failure instead of a skipped test.
