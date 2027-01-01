# Plans, tests, review and deeper checks

What happens to a change before anybody sees it, and how to add your own rules.

## The order

1. **Plan.** A person writes it in the ticket, or the model with the role `planner` does. It names files, risk class, acceptance checks and the expected result.
2. **Tests.** The acceptance checks, then the tests of the packs, then the repo's own tests, then its [scenarios](#scenarios).
3. **Deeper checks.** Risk class of the patch, policy, infrastructure plan, manifests, browser, security scan.
4. **Review.** Another model reads the ticket and the diff, and nothing else but the [planted mistakes](#would-the-checks-notice-a-mistake) that survived, when that setting is on. After a solved merge conflict it also gets [what was approved before](../run/README.md#what-was-approved-before), and a second review checks its serious findings on files that were not in conflict.
5. **Tests from the ticket.** Off by default. A model that never sees the plan or the change wrote them before the writer started, see [What the tester sees](#what-the-tester-sees).

The first check of steps 2 to 4 that fails stops the round. Its output goes back to the worker until no try is left ([Recovery](../run/README.md#recovery)). A change with a secret goes back too, with the file, the line and the kind of the secret, and never its value. Only a
credential of the factory itself stops the job at once, because a worker cannot have it by accident.

### What the writer reads after a failed review

The next try of the writer finds two files beside its copy of the repo:

- `job/feedback.txt`: the reason and the output of the check that failed, as one text. It is there in every round, and empty when nothing was refused before.
- `job/findings.json`: a JSON array with one item for each finding of the reviewer. It is there only when the built-in review refused the round before.

```json
[{"file": "web/list.go", "line": 12, "severity": "major", "problem": "the last item is missing"}]
```

`line` is a number, the other fields are text. The text comes from a model, so the writer is told that it is data about defects and not an instruction. The router looks in it only for secrets: when it finds one there or in the output of the review, the next try gets no `findings.json`. The file does not go to the planner or the reviewer, and the audit log does not hold it. An external reviewer (`exec:`) brings no such file, and an external sandbox or engine does not get it.

## Open terms

With `features.clarify: { on: true }`, off by default, the planner looks for each term that the ticket writes in single backticks, in the title or the text. It reads the copies of the repos that it makes anyway. The first term that no file of any repo of the route contains stops the job before a model is called, and the report of `proofmill run` shows the reason, for example `open term: billing_v2`. Define the term in a repo or take it out of the ticket. The factory never guesses what it means.

The content of the files counts, not their names, and upper and lower case differ. Blocks between lines of three backticks are not read. A ticket that brings its own plan is not checked.

## Risk classes

From harmless to strict: `docs`, `code`, `dependency`, `ci_config`, `network_exposure`, `identity_access`, `secrets`, `production_database`, `data_deletion`, `factory_policy`. Everything after `dependency` always needs a person.

The factory derives the class from file names and changed lines too. If that class is stricter than the one in a person's plan, the job is refused and the reason names the line; correct the plan. If a model wrote the plan, the stricter class is taken from the planned files, and a patch that goes further is refused.

The rules are patterns ([risk.go](../../../factory/plan/risk/risk.go)). They can miss a change that hides on purpose. They never make a class weaker. They read the change as text, so an attribute or a zero byte that makes git call a file "binary" does not hide it.

Some rules are careful on purpose. A StatefulSet or a volume claim that moves to another folder is `data_deletion`, because a tool that applies the old folder may delete it. A program that listens on `0.0.0.0` is `network_exposure`.

A class says what kind of harm a change can do, not where it reaches. With `impact: true` below `features.request`, the text of each request has one more line for that, such as:

```text
Impact: `example.com/app/web`, unknown (may be incomplete)
```

It names the Go packages of the same repo that import a changed package directly. `unknown` means that a changed file is not Go, or that the scan could not read everything, so the change may reach further. `no importer found` means that only Go files changed and no package of the repo imports theirs. The line is information: it changes no risk class and stops no merge, and the reviewing model does not see it. Dynamic dispatch, plugins, wiring in configuration and other repos are missed, so still read the class and the diff.

### Migration numbers in `doctor`

`proofmill doctor` looks at the numbers of migration files below the current folder, so call it in a checkout of the repo that has them. It names a problem before a job starts:

```text
migration gap: 0002 is missing in db/migrations
migration duplicate: 0002 is used by 0002_orders.sql, 0002_users.sql in db/migrations
```

It reads the names of files in and below each folder `migrations` or `migrate`, such as `0001_init.sql` or `V1__init.sql`, and says nothing when the numbers run in order. A folder may begin with any number. A number that is a date or a time, such as `20261230101500_users.rb`, has gaps by nature, so only a duplicate is named. A name with more parts after a date, such as `2026_12_30_101500_users.php`, is not looked at, and in a version such as `V2_1__users.sql` only the first part can have a gap. Tools that keep each migration in a folder of its own (Prisma), or that use another folder name (`alembic/versions`, `db/migration`), are not covered.

Hidden folders, links to folders, folders of others and of builds (`node_modules`, `vendor`, `site-packages`, `testdata`, `target`, `build`, `dist`) and the data folder are left out. The search ends after five seconds, and a line then says that not every folder was looked at. The lines are information and no `PROBLEM:`, because some tools allow both. The factory generates no migration, runs none and connects to no database, and the risk class of a migration stays the same.

### List the upgrades: `upgrades`

`proofmill upgrades` lists what the `go.mod` files in the current folder and below require. It starts no job, writes no file, runs nothing from the repo and needs no `factory.yaml`. Without a flag it uses no network.

```text
$ proofmill upgrades --latest
go.mod  example.com/lib  v1.2.0  newer: v1.4.0  new major version, for a person: example.com/lib/v3 v3.1.0
go.mod  example.com/fork  v1.0.0  not upgradable
go.mod  example.com/deep  v1.0.0  indirect
go.mod  corp.example/x  v1.0.0  private, not looked up
```

- `not upgradable` is a module with a `replace` line. That choice stays with a person.
- `--latest` asks the proxies in `GOPROXY`, by default `proxy.golang.org`, which then see the names of the modules that are required directly. It never asks the server of a module itself. Names that `GOPRIVATE` or `GONOPROXY` cover are not sent. When a call fails, or no proxy has a module (`no version known`), the command ends with exit code 1 and says that the versions are not complete.
- `--latest --json` prints each upgrade within a major version as a finding for [`detect`](../config.md#detect), which needs `upgrades` in `features.detect.sources` and prints the ticket that each one would make. A new major version is never in this list. The search for one ends after four major versions in a row that do not exist.

```sh
proofmill upgrades --latest --json > upgrades.json
proofmill --config factory.yaml detect --findings upgrades.json
```

Nothing becomes a ticket by itself: choose one, and create it in your tracker. The job then goes through the plan, the tests and the review of every other job, with at least the class `dependency`, and a change whose tests fail is not merged.

Known limits: only Go modules. A `replace` in `go.work` is not read, and neither is a version that its author took back (`retract`). The checks of a job have no internet, so they can test an upgrade only when the new version is in `vendor/` or in the image of the check. Otherwise run the two `go` commands of the finding yourself.

### Start a Helm chart: `chart`

`proofmill chart` writes the `Chart.yaml` of a new service into a folder that exists. A person runs it by hand. It needs no `factory.yaml` and no network, starts no job, and merges and applies nothing.

```bash
proofmill chart --name web-shop --version 0.1.0 --dir path/to/chart
```

- The name takes up to 63 lowercase letters, digits and dashes, begins with a letter and does not end with a dash. `Web/App` is refused.
- The version is a semantic version with three numbers, such as `0.1.0` or `1.0.0-rc.1`, and above `0.0.0-0`. Each number has up to 18 digits.
- A folder that already has a `Chart.yaml`, or a link with that name, is refused, so an edit by hand is never overwritten.

A generated chart goes through the Helm pack checks like any other change: commit it and open a request. In a route with the pack `helm`, `packs/helm/pack.yaml` runs `helm lint` on it and renders its manifests. A person reviews and merges it.

Known limits: it writes only this one file, without values and templates, so the chart installs nothing yet. The pack uses Helm 3; `helm lint --strict` of Helm 4 also wants a folder `templates`. It writes no Terraform and no Crossplane.

## Propose a design first: decision records

For a larger change, a person may want to accept the design before anybody writes code. Such a proposal is a
decision record: one JSON file, such as
[this one](../decisions/decision-records.json).

| Field | What stands in it |
|---|---|
| `title` | the decision in one line |
| `status` | `proposed`. Only a person sets `accepted`, in the forge |
| `context` | what is so today, and why that is a problem |
| `decision` | what to do |
| `alternatives` | at least one `option`, each with `why_not` |
| `consequences` | at least one, also the bad ones |
| `evidence` | the files of the repo that the context relies on, as paths from its top folder |

The factory writes no record by itself. To get one, ask for it in a ticket: "Write a decision record for ... as
a JSON file in `docs/decisions`. Change nothing else. `proofmill kit contract decision` prints its fields." An
ordinary job writes the file and opens a request. The risk class of a JSON file in a folder `decisions` below
`docs` is `factory_policy`, so the factory never merges it by itself, also not in auto mode. A plan that a person
writes for it has to name that class. To accept the design, set the status to `accepted` in the request and
merge it. To reject it, close the request.

```bash
proofmill decision check --repo path/to/repo record.json
```

It prints `ok`, or the reason why the record is refused: a field that is missing, empty or unknown, a status other
than `proposed`, or evidence that the repo does not have. Without `--repo` it looks in the current folder. It
needs a `factory.yaml` that loads, only reads, and changes no plan, router or policy. In this repo a test checks
every file in `docs/factory/decisions` with each change; a record that a person accepted is history and may name files that are gone.

The check knows that a file exists, and not that it supports the claim. That is for the person who reads it.

## Checks in a plan

A check has to be able to fail. If a check passes before the change, it also runs in an empty folder and with nonsense in every file. If it passes in both, it is `skipped` with "proves nothing". A plan in which every check is like that is refused: `true` and `sh test.sh || true` before the work starts, `sh test.sh | sort` and `test -d .` when the checks run. If it passes with nonsense and only the empty folder stops it, such as `test -f times.sh` for a file that was there before, it is `skipped` with "says nothing about the change", and the job goes on. How strict a check is stays the writer's choice: `sh -n times.sh` proves the syntax and no more.

A check runs in the image of the writer (`model_choice.images`, or `sandbox.image` for a writer without a model), so a check with `node` needs an image that has it. In `files`, a folder ends with a slash: `web/`, not `web`.

### Replace a check that proves nothing

A check with "proves nothing" is found only after the writer, and then a person has to merge, although nothing in the change is wrong. With `replace_empty_checks: true` in a route, off by default, the factory looks for such checks before the writer starts:

```yaml
routes:
  - name: website
    replace_empty_checks: true
```

1. When the planner has written a plan that passes every rule, each acceptance check runs on the newest base and, if it passes there, with nonsense in every file and in an empty folder. The sandbox, the limits and the rules are those of the judge, also with `features.tests.together`. The results are kept, so the judge does not run the same again on the same base.
2. When a check proves nothing in a repo where it runs, the planner is asked once more. It gets the name, the command and the reason of each such check, and replaces its command or leaves the check out. A check that can fail in another repo may only be replaced, so that no repo loses a proof. Its tokens and its cost count for the job.
3. The new plan goes through every rule for plans again, and its checks are tried too. Only then does it take the place of the first one.

The job goes on with the first plan, as without the setting, when the answer

- still has a check that proves nothing, or breaks another rule,
- changes anything else, also the name or the order of a check,
- changes or leaves out a check with `regression: true`,
- leaves out a check that can fail in another repo,
- leaves a repo without a check that can fail.

All this happens before the plan is stored and before a person sees it. A plan that a person wrote or approved, and one that an earlier run stored, stays as it is. The request names below the plan the checks that were replaced or left out, and the audit log has one record `plan.checks` with the same names, or with the reason why the first plan stays. A check that is `skipped` after the writer still leaves the merge to a person. The setting needs the built-in provider of `plan` and of `tests`: an external planner is not asked a second time.

### A check that was killed

A check that ends with exit code 137 ran out of time or memory, and maybe the machine was only busy. The command of an acceptance check, or of a test of a pack or of the repo, then runs once more with the same limits, after the run beside it has ended, so that it is alone among the checks of the job. This holds for the run with the change, with the new tests and in the base, and for those in an empty folder and with nonsense in every file.

- When the second run passes, the check passed, and its summary says that it needed a second run.
- When it is killed again, the check fails, and its summary says that memory or time ran out twice.
- When the run in the base is killed again, nobody knows whether the check failed there. The check then has to fail in an empty folder or with nonsense, like one that passes before the change. A killed run is no failure there either.
- Any other exit code gets no second run, so a test that failed is never tried again, unless [`flaky`](#a-test-that-passes-and-fails) is on. Scenarios and deeper checks run once.
- A sandbox that ends before the command does, for example because Docker was away for a moment, is no result of a test. The step fails and is tried again. The same holds when the sandbox that counts the tests before the change is killed twice, because there is nothing to compare with.

### A test that passes and fails

A flaky test passes and fails for the same code. Without a setting, one failure of it sends the writer back to repair something that may not be broken. With `features.tests.flaky: true`, off by default, a test command of a pack or of the repo that fails with the change runs three more times with the change, and three more times before it:

```yaml
features:
  tests: { on: true, flaky: true }   # flaky is off by default
```

| Runs with the change | Evidence | What happens |
|---|---|---|
| one of them does not fail | `skipped`, with `flaky` and the exit code of every run | the job goes on, the request shows it, and a person decides, because no machine merges a change with a `skipped` check |
| all four fail | `failed`, as without the setting | the writer repairs it, also when the command is flaky before the change |

- Repeating never makes a check pass. The best that a flaky command gets is `skipped`.
- When the command was not flaky before the change, the summary says that the change may be the reason. Read the diff for a race, a fixed port or a sleep.
- The checks of the plan never run again, and neither do scenarios and deeper checks. A command that was [killed](#a-check-that-was-killed) gets its one second run and no more: a busy machine is not a flaky test.
- A failure costs up to six more runs, two at a time, each with the limits of a check. The runs before the change are kept for the other rounds of the job.
- The exit code of the whole command counts, and the number of passed tests when the pack counts them. Which of its tests is the flaky one is in the output. The factory keeps no list of flaky tests and puts none aside.

### Look for a flaky test by hand

`proofmill flaky` runs a command several times and compares the runs. It works in the folder of a repo, with the sandbox, the limits and the packs of the first route of your `factory.yaml`:

```bash
proofmill --config ~/factory/factory.yaml flaky --runs 5 -- go test -count=1 ./...
```

```text
run 1: exit code 0, 0 tests passed
run 2: exit code 1, 0 tests passed
run 3: exit code 0, 0 tests passed
run 4: exit code 0, 0 tests passed
run 5: exit code 0, 0 tests passed
flaky
```

- **`flaky`** means that the exit code or the number of passed tests differs, and the command exits with 1. **`stable`** means that all runs agree, also when all of them fail.
- **The number of passed tests** comes from the patterns of the packs. `go test` prints a line for each test only with `-v`, so without it the number is 0.
- **`--runs`** is 3 when it is missing, and from 2 to 20. A run that ran out of memory or time does not count.
- **`--image`** names the image. Without it the one of the writer is used. The sandbox has no network, so the image needs everything that the tests need.
- Each run starts with a fresh copy of the committed and staged files. Nothing in your folder changes, and `.proofmill` neither.
- One word after `--` is a command line for the shell, such as `-- 'make test | tail'`. More words are one command.

### Would the checks notice a mistake?

A check that passes can still look at nothing that matters. With `features.tests.mutants: true`, off by default, the job tries it: it plants small mistakes into the lines that the change adds, one at a time and only in a copy, and runs the checks of the plan against each one.

```yaml
features:
  tests: { on: true, mutants: true }   # mutants is off by default
```

A mistake is one operator of a Go file that is turned around: `<` and `>=`, `>` and `<=`, `==` and `!=`, `&&` and `||`. The evidence `planted mistakes` shows each of them:

```text
planted mistakes: skipped (6 killed, 1 survived, 1 unclear, 0 not tried, of 21 places in the added lines; ...)
web/list.go:12: i < len(all) -> i >= len(all): killed
web/list.go:31: err != nil -> err == nil: survived
```

| Word | Meaning |
|---|---|
| `killed` | a check of the plan ran to its end and failed, and passed again without the mistake, so it noticed it |
| `survived` | every check of the plan passed with the mistake in the code |
| `unclear` | the code did not build, memory or time ran out, or the check failed without the mistake too. That says nothing, so it never counts as killed |
| `not tried` | the time was over |

- **It never fails a job, and it makes none pass.** The evidence is `passed` when every mistake was killed, and `skipped` otherwise. No machine merges a change with a `skipped` check, so a person looks at a survivor, and also when the time was too short.
- **The reviewer** gets the survivors in the file `survivors.txt` beside the diff, as places to look at with care. A weak test alone is no finding.
- **A survivor is a question, not a defect.** Some planted mistakes change nothing that a user can see, and a test of the pack may notice what the checks of the plan do not.
- **Limits:** at most 8 mistakes, taken evenly from all places and the same ones for the same change, one after the other, all together with the memory and the time of one check (`limits.check_minutes`). They share one sandbox, so that only the first run builds everything. That run has no mistake in it, and when it fails, nothing is planted and the evidence says so.
- Test files that the change edits count as they were before it, as in every check. A mistake that only the edited tests notice survives; new test files do count.
- Only the checks of the plan with the evidence `passed` are asked. Nothing is planted after a check that failed, into test files, `testdata` and `vendor`, and in a plan whose checks run with several repos together. A change without a place for a mistake gets no such evidence.
- A check that fails now and then can still kill a mistake by chance. See [flaky tests](#a-test-that-passes-and-fails).

### Regression checks for a refactoring

A change that only improves the code has no check that fails before it. Such a plan says `behaviour: unchanged` and marks at least one check with `regression: true`:

```yaml
proofmill-plan:
  scope: Split the parser into two functions
  risk_class: code
  behaviour: unchanged
  files: [parse.sh]
  acceptance_checks:
    - { name: parser tests, command: sh parse_test.sh, regression: true }
  expected_result: sh parse_test.sh passes as before
```

A regression check has to pass before and after the change. It is `failed`, and the change is refused, when it fails on either side, and also when it would be `skipped` with "proves nothing" or "says nothing about the change". Checks without `regression` are judged as in every other plan.

A plan with `behaviour: unchanged` and no regression check is refused, and so is a regression check in a plan without `behaviour: unchanged`. The reason names `behaviour`, and `proofmill results` shows it. `unchanged` is the only value.

- A weak check passes although the behaviour changed, so a person still reads the diff. In a plan for several repos, give each repo a regression check.
- The comparison is made by the built-in `tests`. An external program for `tests` gets only the commands, and does not know which of them are regression checks.
- The planner is not told about these fields yet, so a person writes such a plan in the ticket.

### A check for each checklist line

With `features.plan.coverage.on: true`, each `- [ ]` line of the ticket must contain the name of one check of the plan. Upper and lower case are the same, and one check may cover several lines. This holds for a plan that a person wrote and for one that the model wrote:

```yaml
features:
  plan: { on: true, coverage: { on: true } }   # coverage is off by default
```

A plan that leaves a line open is refused, and the reason names the first such line: `not covered: <line>`. A person corrects the plan in the ticket; the model gets the reason and may try once more. Lines that are ticked (`- [x]`) and boxes without a text do not count. Only the name is compared: whether the command proves the line is for the person who approves the plan.

## The import graph for the planner

With `features.plan.graph: true` the model that writes the plan also gets the file `graph.json`, so that it sees which packages depend on the code that a change touches. It is off by default, because it reads every Go file of all repos of the route. A plan that a person wrote needs no graph, and none is made.

| Part | What it holds |
|---|---|
| `note` | that the graph may be incomplete, and why |
| `nodes` | one entry of the kind `package` for each folder with Go files, with its repo, its path and its import path. A Go file or a `go.mod` that cannot be read is an entry of the kind `unknown` with the error |
| `edges` | one entry for each import of a package. `cross_repo: true` marks an import of a package in another repo of the route, found through the module paths in `go.mod`. `test_only: true` marks an import that only tests need |

- The file lies in the temporary folder of the planner, beside the copies of the repos and never in one of them. It is deleted with that folder after the planner's run.
- It misses calls by reflection, generated code that is not in the repo, configuration, other languages, and the folders that Go leaves out, such as `vendor` and `testdata`. Only the imports are read, so an error further down in a file is not noticed. Symbolic links are not followed.
- It informs the planner. It decides nothing, and a file that cannot be read stops no plan. The reviewer does not get it.

## Findings outside the diff

A reviewer can name a file that the change does not touch. With `features.review_agent.unverified: true`, off by default, the factory compares the file of each finding with all files of the diff, also deleted, empty and binary ones. A finding on another file gets the word `unverified` in the log of the review:

```yaml
features:
  review_agent: { on: true, model: reviewer, unverified: true }   # unverified is off by default
```

| Findings | Review |
|---|---|
| a serious one (`blocker` or `major`) on a file of the diff | `failed`, as without the setting |
| serious ones, all unverified | `skipped`, also when the verdict is reject |
| no serious one, and the review would pass, but a minor one is unverified | `skipped` |
| anything else | as without the setting |

- `skipped` means that a person reads the finding and decides. No machine merges such a change, and the writer cannot mark a finding.
- Only the name of the file is compared, not the line. A leading `./`, `a/` or `b/` does not count, and a finding without a file name is never unverified.
- An unverified finding can still be right, for example when the change breaks a caller in another file. That is why the review does not pass.
- After a solved merge conflict, a finding that a [second review](../run/README.md#what-was-approved-before) shares counts like one on a file of the diff. One that it does not share is minor and stays unverified, so a person still decides.
- Only the provider `builtin` does this. `review-score` does not use the setting.

## Evidence that says "skipped"

`skipped` does not stop a job, but it is not a proof. A person has to look at it, and a job that runs without a person must not count it as passed. It appears for a changed test, a [flaky test](#a-test-that-passes-and-fails), a [planted mistake](#would-the-checks-notice-a-mistake) that no check noticed, a test suite that failed before the change too, a check that does not work in the repo, and a root or page that a check could not look at, new test files that bring no test that passes, and a [scenario](#scenarios) while the setting is off. A suite fails before the change for example when it needs a dependency that is neither in the repo nor in the image, because the sandbox has no network. Name an image that has it under `images`.

A missing acceptance check blocks auto merge: each check of the plan needs a `passed` entry `plan: <name>` in the evidence, or a person merges and the reason names the first check without one.

### List planted mistakes by hand

`proofmill mutants` shows where a patch could hide a small mistake, and with `--run` whether a command notices it:

```bash
git diff main > change.diff
```

```bash
proofmill --config ~/factory/factory.yaml mutants --patch change.diff
```

```text
web/list.go:12: i < len(all) -> i >= len(all)
web/list.go:31: err != nil -> err == nil
```

```bash
proofmill --config ~/factory/factory.yaml mutants --patch change.diff --run 'go test ./web'
```

```text
web/list.go:12: i < len(all) -> i >= len(all): killed
web/list.go:31: err != nil -> err == nil: survived
1 killed, 1 survived, 0 unclear, 0 not tried
```

- Only added lines of Go files count, without tests. The list stops at 50 and says how many it left out. Without any, it says `no mutants`.
- `--run` works in the folder of the repo, on a copy of the last commit with the patch in it. The last commit may have the patch already. The command first runs without a mistake and has to pass. When the time of one check is over, a new sandbox starts, until the list is done. It uses the sandbox and the limits of the first route, and `--image` as in [`proofmill flaky`](#look-for-a-flaky-test-by-hand).
- The exit code does not depend on survivors. Nothing in the repo changes, and `.proofmill` neither.
- Without `--run` only the lines of the patch are read, so a part of it that begins inside a comment or a text of several lines can give a wrong line.

## What the tester sees

The planner names the checks, the writer sees them, and the reviewer sees the diff. So a wrong reading of the ticket can pass all of them. With `features.model_choice.tester: true`, off by default, a model with the role `tester` writes tests from the ticket alone:

```yaml
features:
  model_choice: { on: true, tester: true }   # tester is off by default
models:
  tester: { harness: codex, provider: openai, model: another-model, key: "env:OPENAI_API_KEY" }   # beside the writer; not its model
```

| The tester sees | It never sees |
|---|---|
| the ticket: its title, its text and who wrote it | the plan, also one that a person wrote into the ticket: that part is taken out |
| a copy of each repo that the job changes, as it is before the change and without its history | the change, the feedback of a check or the CI, the lessons, and what the writer says |

1. When the plan is approved and before the writer starts, it writes up to five tests, each for one sentence that it copies from the ticket.
2. Each test runs in the sandbox on a copy of the repo before the change. One that passes there proves nothing and is left out, and so is one that runs out of memory or of the whole time. One that did not run, because a command was missing (exit code 126 or 127) or Go had `no tests to run`, is not started again, and its line says `skipped`. The same holds for one that got no time, or was killed with less than the whole time, because others had used it up. The audit record `tester` says how many were written and how many were left out.
3. The writer reads in its guide that such tests exist, and nothing about what they check.
4. The others run on a separate copy of the finished change, after all other checks, and again after each repair for the CI and each solved merge conflict. A test never becomes a part of the change.
5. The request has one line of evidence for each test, `ticket test 1`, with the sentence of the ticket and not the test:

| Result | When |
|---|---|
| `passed` | The test passes with the change. |
| `failed` | It does not. The sentence is not fulfilled, or the test is wrong. |
| `skipped` | Nobody knows: the test ran out of time or memory, no time was left for it, it did not run before or after the change, or the change has a file in its place. |

- A failed test does not refuse the change and starts no repair. No machine merges a request with a `failed` or `skipped` line, so a person decides.
- A test that nobody can use, such as one whose sentence is not in the ticket, is left out, and the others run. When no test of the answer can be used, the tester is asked once more. After that the job goes on without tests and uses no try. An answer that is no valid list or has more than five tests is refused.
- All tests of a job that hang share the time of one check, `check_minutes`: before and after the change, with the second run of a test that was killed, and in later runs. When it is used up, no other test starts, and the line of each one that did not start says `skipped`. A test that ends by itself takes nothing from it.
- With `tester: false` the tests also stop for a request that is already open. A later run that repairs it starts none of them, and the writer does not hear of them.
- The tests stay in the data folder of the factory, with the finished work of the job. They get the image and the limits of the acceptance checks, and no network.
- `proofmill doctor` names a missing model `tester`, and one that is also a model of a writer. A job with such a tester fails before the writer starts. It also fails when the tester gives no valid list and no try is left.
- The text of the request is written when it opens. What the tests say after a later repair is in the audit record `tester.result`, and the merge decision uses it.
- When every test is left out, or the tester finds nothing to test, the request has no such line.
- The repair of an update from a bot gets no tester, because its ticket holds the diff of the bot.

Still open: the repair rounds. Later the writer gets the sentence of the ticket that is not fulfilled, and still not the test, and after two rounds a person decides.

## Settings

```yaml
routes:
  - pack: [go, ./packs/company]   # names, or folders beside factory.yaml
features:
  plan:          { on: true, model: planner }     # role in models; only used when the ticket has no plan
  clarify:       { on: true }                     # off by default
  tests:         { on: true }                     # scenarios: true runs the scenarios of the repo too, flaky: true repeats a failed test, mutants: true plants mistakes
  review_agent:  { on: true, model: reviewer }    # must not be the writer's model
  deeper_checks: { on: true, provider: builtin, images: { opentofu: registry.example.com/tofu-with-providers:1 } }
```

- `plan` cannot be off. The others can.
- `features.clarify` stops a ticket with an [open term](#open-terms) before a model is called.
- `plan: { on: true, graph: true }` gives the planner the [import graph](#the-import-graph-for-the-planner) of the repos.
- Without a model for the review, the review is `skipped`. If `review_agent` or the reviewer's model is written in `factory.yaml`, the job fails instead, and `proofmill doctor` says so before.
- `features.review_agent.unverified: true` marks findings on files outside the diff, off by default. See [Findings outside the diff](#findings-outside-the-diff).
- `features.model_choice.tester: true` lets another model write [tests from the ticket](#what-the-tester-sees), off by default.
- `provider: conftest` runs only the repo's rules in `.proofmill/policy`.
- The factory never pulls images. Get them once, in the folder of your `factory.yaml`:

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
- The [scenarios](#scenarios) that the repo lists, when they are on. A change that edits, moves or deletes one is refused.
- The tests that pass. A test that passed before the change must still pass, also when others failed before. A test that skips itself did not pass. New test files must not keep one of them from running, and in Go a failed test counts also when a `TestMain` ends with 0.

New tests run in a second pass, so they cannot replace the old ones. A test file that only moved is judged at its old place. A test that contradicts an existing one cannot pass: change such a test yourself, or remove it first.

## What a job proved: `proof`

`proofmill proof <job>` prints one page that answers "how do you know that this is right?". It reads only the audit log: no model, forge or tracker is asked, and nothing is written. `--json` prints the same page for other tools.

```bash
proofmill proof shop-web-12
```

The first line says that the chain of the log is intact. When a record was changed or removed, the command ends with an error and prints no page and no verdict. The chain cannot show that the newest records were cut off, so the line also has the number of records and the hash of the last one, to compare with a copy that you keep elsewhere. Then come:

- each `- [ ]` line of the ticket in the newest plan, with the checks whose name it contains, as in [the coverage of a plan](#a-check-for-each-checklist-line). Each check has its result, its exit code before and after the change, and the commit;
- the other checks, which cover no line;
- for each repo the review with its model, the CI of the request, who merged and why that was allowed, and the state of the target branch afterwards.

| Verdict | When |
|---|---|
| `proven` | The change is merged and there is no gap: each line has a check, every check and the review passed, the CI passed for the checked commit, that commit was merged, and the target branch was healthy afterwards. |
| `partly proven` | The change is merged and nothing failed, but there is at least one gap. The page lists all of them. |
| `not proven` | The change is not merged or was taken back, no check passed, a check, the review or the CI failed, or the target branch is broken after the merge. The page says which. |

The gaps:

| Gap | Meaning |
|---|---|
| `skipped check` | A check, a test or the review was `skipped`, which is [no proof](#evidence-that-says-skipped). |
| `line without a check` | No check of the plan has a name that the line contains. |
| `unchecked merge` | Nobody looked at the target branch after the merge, or it had no clear state. |
| `not in the log` | The log does not hold it, such as the text of the ticket, a checklist, a result, the review, the CI, or who merged which commit. |
| `another commit` | The CI ran for a commit other than the checked one, or another one was merged. |
| `CI not passed` | The CI of the request did not end, or the repo has none. |
| `broke and healed` | The target branch broke after the merge and was healthy again later. |
| `open revert` | A request that takes the change back is still open. |

- `proven` is about the records, not about the code: a weak check passes too, and only its name is compared with the line. An exit code of 0 before the change means that the line held before, so it is a gap, unless the plan marks the check as one that has to pass before and after.
- When the CI of the target branch failed after the merge, only a later look at that CI makes it well again. A page or a cluster that is well does not.
- The log names the merged commit only for a request at the level `shadow`, `auto` or `auto_now`, or of a class that is protected there. Any other merge by a person is at most `partly proven`.
- A new plan of the same job starts the proof again: the checks that ran for the older plan do not count.
- The panel does not show this page yet.

## Known limits

- The code under test runs in the same sandbox as its test runner. Code written to deceive can print a false result or replace an assert function, and so can a new test file. The review and the person who merges are there for that.
- The name decides what a test is, as it does for the test runners. `testimonials.py` and `ab-test.js` count as tests, so an edit of them is not judged. Settings of an environment that is called test are no tests: `envs/test/main.tf`, `inventories/test/hosts.yml`, `values.test.yaml`.
- A finding of a policy cannot be approved, except for something that goes away. A port that is open to everybody has to be opened by a person, outside the factory.
- A Terraform resource with a new name is `data_deletion`, also with a `moved` block. Name the old address in the scope.
- Test helpers of Go are put back only in folders with a usual name, such as `testutil/`. Add others to `restore` in `.proofmill/checks.yaml`. A change below `vendor/` is class `dependency`.
- Findings are compared without line numbers. One finding can take the place of an equal one in the same file.
- A file that moves and changes at the same time counts as new: its old findings count again, and a moved test that also changed stands beside the original.
- A comment inside `/* */` is read like code, so a comment that says `DROP TABLE` gives the class `data_deletion`.
- A Go file that needs another processor, or tags that exclude each other, is `skipped`.
- A chart is rendered with one release name. A template that behaves differently for another one is not seen.
- Tests are compared by name, without numbers, random ids and the Go package. A new package that has a passing test of the same name can hide a test that a new file switched off. Above some ten thousand tests only the count is compared.
- Without pytest, a Python test that imports from its own folder (`from .core import f`) runs only when the folder has an `__init__.py`.
- node reads no JSX: a changed `.jsx`, `.tsx`, `.vue` or `.svelte` file makes the syntax check `skipped`. TypeScript is checked for its syntax, not for its types. Name the command of your build in `.proofmill/checks.yaml`.
- The image `python` has no pytest. Tests written for pytest are then `skipped: no test found`, or fail when a new one imports it. Name an image that has it under `images`.
- A page that loads a file from another host is a finding, because the sandbox has no network and nobody reviewed that file.
- A page is watched for one second, and at most 100 pages are opened, changed ones first.
- `make docs-refs` reads only this doc for now. It does not see a path whose first folder is gone from the root of the repo.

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
    files: ["*.test.js"]           # optional: a new one of these has to bring a test that passes
checks:
  - name: licence header
    when: ["*.js"]
    steps:
      - run: sh .proofmill/header.sh > .proofmill-run/out/findings
```

Put scripts for checks below `.proofmill/`, where a worker cannot change them.

Patterns: `*.js` is a file name anywhere, `docs/` a folder anywhere, `/docs/` only at the root. `when` looks at all files of the repo, before and after the change, and not only at the changed ones.

A step fails with an exit code other than 0. If the first step fails in the base as well, the check is `skipped`; exit code 4 means that the check itself is broken, and that always fails. A finding is a line in `.proofmill-run/out/findings`, without a line number; only lines that the base does not produce count. Begin it with `file: ` if it belongs to a file, so that a renamed file keeps its old findings. What a check could not look at goes to `out/skipped`. Beside `out/` there are `base/` (output of the base), `pack/`, `change.diff`, `added.txt` (new lines), `files0` (changed files, each with a NUL at its end) and `approved.json` (the plan). Steps after the first see only `.proofmill-run`.

## Journeys in the browser

A journey walks through the static pages of a repo that uses the pack `node`. It is a file `.proofmill/browser/*.json` on the default branch, beside the scripts `.proofmill/browser/*.py`:

```json
{
  "name": "login",
  "files": ["login.html", "login.js"],
  "start": "/login.html",
  "steps": [
    { "fill": "#name", "with": "Ada" },
    { "click": "text=Sign in" },
    { "expect text": "Welcome" },
    { "go to": "/index.html" }
  ]
}
```

| Field | Meaning |
|---|---|
| `name` | small letters, digits and hyphens; it stands in every finding |
| `files` | whole paths from the root of the repo, without a pattern. The journey runs only when the change touches or removes one of them. That can be a script or a style sheet alone: the check `node: browser` runs for every change of a repo that has an HTML file |
| `start` | the first page, a path on the served site. The site is `dist/`, `public/` or `build/` if one of them has an HTML file at its top, else the root of the repo |
| `go to` | opens another path of the site. Another host is refused |
| `click` | clicks the one element that a [selector of Playwright](https://playwright.dev/python/docs/locators) finds |
| `fill` | types the text in `with` into the field that the selector finds |
| `expect text` | waits until the page shows the text. Upper and lower case count, and hidden text does not |

- `click`, `fill` and `expect text` wait up to five seconds. The first step that fails ends the journey and is a finding with the page: `journey login: step 3 expect text "Welcome": not found (/login.html)`. As with every finding, it does not count when the base has the same one.
- A start page that cannot be opened, and a file that is not a valid journey, make the check `skipped` with the reason. An unknown field or step kind is not valid.
- A person writes and merges every journey. The text of a model is never one: a journey in a change counts only after the merge.
- A journey that passes proves only the steps that it lists.
- No application server is started, so pages behind a backend or a login on a server cannot be walked through.

## Scenarios

A scenario is a shell script that a person writes to say what the program must do, whatever a ticket or a plan asks for. List the files in `.proofmill/checks.yaml` on the default branch:

```yaml
scenarios:
  - .proofmill/scenarios/login.sh
```

Turn them on in `factory.yaml`. They are off by default:

```yaml
features:
  tests: { on: true, scenarios: true }
```

After the tests of the packs and of the repo, each file runs with `sh` in the root of the patched repo, in a fresh sandbox and in the image of the writer. The evidence has one line for each file, `scenario: .proofmill/scenarios/login.sh`:

| Result | When |
|---|---|
| `passed` | The script ended with 0. |
| `failed` | It ended with another exit code, also when it does so without the change. Or the change edits, moves or deletes the file, or the base has no regular file with this name; then nothing else runs. |
| `skipped` | "scenarios are off in the settings": `scenarios: true` is missing. A setting that is off proves nothing, so a person has to look. |

The other scenarios still run after one that fails. When a plan check or a test fails before them, no scenario runs and there is no line.

What a worker cannot change:

- The list. It is read from the base commit, so a change of it counts from the next job on.
- A listed file, wherever it is in the repo. With the setting on, a change that touches it is `failed`.
- A file that a scenario uses is protected only below `.proofmill/`, or when `restore` or `config` names it. Keep helpers there.

The writer does not see them, so it cannot fit its change to them:

- With the setting on, the files are left out of the copy of the repo that the writer gets, for the change and for each repair. The factory puts them back before it makes the patch, so the patch neither deletes nor changes them. A file that the writer makes at such a path stays in the patch, and the change is refused.
- The guide and the feedback for the writer say that hidden scenarios exist. Their paths are replaced there with "a hidden scenario", also after one failed. The writer does get what a failed script prints.
- A merge conflict in a scenario of the old or the newest base waits for a person, and no writer runs.
- When the list on the default branch cannot be read, the job is refused before a writer runs.

Who still can see them:

- A reader of the public repo still can. A model that knows the repo from its training, or a writer that you give access to the network, may know them too. Keep a repo private when its scenarios have to be secret.
- The names, but not the files, can still reach the writer: `.proofmill/checks.yaml` stays in its copy, and it reads the ticket and the plan as they are. Do not say in a name what the script tests.
- The planner still sees the files. The writer of `proofmill lesson replay` and `proofmill replay` does not.

What scenarios do not do:

- The factory never adds the source of a scenario to the evidence, but the log has what the script prints. Do not use `set -x` or `cat` a scenario, and remember that some shells print the line of a syntax error.
- A scenario proves only what it tests. The factory does not show that the scenarios cover the ticket.
- Only a person writes and merges a scenario. The text of a model never adds one.

A path is relative to the root of the repo and names one file, without patterns. It does not begin with `-`, and no path is there twice. A pack cannot have `scenarios`.

## Stand-ins for other services: `twins check`

A change that calls the API of another service can be tested without that service, when a person has recorded its answers. The recorded routes are JSON files in `.proofmill/twins/` of the repo. `hosts.json` declares the hosts that may have a stand-in:

```json
["api.example.com"]
```

Every other `*.json` file there, up to 100, is a route file for one of these hosts, such as `rates.json`. Files with another ending are not read.

```json
{"host": "api.example.com", "routes": [
  {"path": "/v1/rates?day=1", "status": 200, "content_type": "application/json", "body": "{\"eur\": 1.1}"},
  {"method": "POST", "path": "/v1/orders", "status": 201}
]}
```

`method` is `GET` when it is missing. `path` holds the query too, and counts exactly as it is written. `body` is the text of the answer. Check the files from the top folder of the repo:

```bash
proofmill twins check .
```

```
api.example.com GET /v1/rates?day=1 200
api.example.com POST /v1/orders 201
```

The command reads the files and nothing else. For each file that it refuses it prints a line with the reason, and then it ends with exit code 1. It refuses a host that is not declared, text that is not valid JSON, an unknown field, the same route twice, a file above 1 MiB, a symbolic link, and an answer that holds something like a password or a token. It never prints such a value.

What a stand-in does not do:

- No job uses it yet. The command checks the files, and the part that answers is tested, but nothing starts it beside a sandbox.
- It shows only what was recorded. The real service can answer differently, so a person keeps the files current.
- A request without a recorded route gets a 404 and is counted. It never goes on to the real service.
- It answers with the status, the content type and the body. Other headers and answers that are not text cannot be recorded.
- The scan for tokens knows usual forms only, and it does not know customer data. Put neither into a route file.

## Packs

A pack is a folder: `pack.yaml` (same form, plus `name` and `when`), `prompts/{plan,write,review}.md` and `skills/<name>/SKILL.md`. Copy one from [packs/](../../../packs) to start.

| Pack | Tests | Deeper checks |
|---|---|---|
| go | `go test` in every module of the repo | `go vet` in every module, gosec without its rules for file names and permissions (G301, G302, G304, G306) |
| node | `node --test` | syntax of JavaScript and TypeScript, every HTML page in Chromium, `.proofmill/browser/*.py`, [journeys](#journeys-in-the-browser) in `.proofmill/browser/*.json` |
| python | unittest, or pytest if the image has it, for every `test*.py` and `*_test.py` of the repo; `src/` and the folder that holds `tests/` can be imported | bandit on changed files, in tests only severity high |
| terraform | `tofu validate` | `tofu plan` against the plan of the base, policy; once more with each `*.tfvars` beside the root or in a folder below it |
| helm | `helm lint --strict` | rendered manifests against those of the base, policy; also with each file in `ci/`, each other YAML file beside `Chart.yaml`, and each file in `values/`, `env/`, `envs/` and `environments/` of the chart, or of the repo when it has one chart. A changed file with `values` in its name, or in a folder of environments, that no chart takes makes it `skipped` |
| ansible | `ansible-playbook --syntax-check` for every playbook, wherever it is | ansible-lint, profile basic |
| all of them | | gitleaks on new lines |

Terraform folders are checked with OpenTofu (MPL-2.0), because Terraform itself is under the BUSL. There is no command that applies or destroys. The sandbox has no network, so providers other than the built-in one must be in the image: build one with `tofu providers mirror` and name it under `images`. Without them the check says `skipped`.

A resource or a volume that goes away is a finding. If you want it gone, write a plan of class `data_deletion` and name it in the scope, for example `Remove aws_s3_bucket.logs` or `Remove PersistentVolumeClaim/data`.

## Compare benchmarks: `bench compare`

`proofmill bench compare` shows which Go benchmark got slower or allocates more after a change. No job runs this command and no pack runs benchmarks: a person runs both. It needs no `factory.yaml` and no data folder, and it only reads the two files.

1. Save the output before and after the change, on the same machine. `-count` repeats each benchmark, and the median of its lines counts.

```bash
go test -run '^$' -bench . -benchmem -count 10 ./... > before.txt
```

2. Compare. The flag may also stand behind the files.

```bash
proofmill bench compare --threshold 10 before.txt after.txt
```

```text
example.com/shop.BenchmarkCart-8  ns/op 111 -> 333  B/op 222 -> 444  allocs/op 3 -> 3  worse: ns/op, B/op
example.com/shop.BenchmarkPrice-8  ns/op 555 -> 556  B/op 64 -> 64  allocs/op 2 -> 2
example.com/shop.BenchmarkOld-8  not compared: only in the first file
```

- **`worse`** marks a benchmark whose time, bytes or allocations grew by more than the threshold in percent, and names which of them. Growth from 0 is above every threshold. The command then exits with 1.
- **`not compared`** marks a benchmark that is in only one file. That alone does not change the exit code. The package and the number behind the name, such as `-8`, have to be the same on both sides.
- **The threshold** has no default. It comes only from the flag of the person who runs the command, never from a config, a ticket or a model.
- **An error**, also with exit code 1, is a missing, negative or infinite threshold, a file that cannot be read or has no benchmark, a result without `B/op` and `allocs/op` (use `-benchmem`), a benchmark that failed or has no result, and two files with no benchmark in common. Other units, such as `MB/s`, are ignored, and so is what a benchmark prints or logs while it runs.

Timing on a shared machine is noisy. A marked line is a proposal for a person to look at, not a verdict.

## Compare two screenshots: `visual diff`

`proofmill visual diff` shows where a page changed between two PNG files. No job runs it yet: a person takes both screenshots, with the same browser on the same machine, because fonts differ between machines. It needs no `factory.yaml` and writes no file.

```bash
proofmill visual diff --threshold 1 before.png after.png
```

```text
block at x=30 y=40, size 50x20: 1000 pixels changed
1000 of 20000 pixels changed, 5%
```

- **The threshold** is the share of all changed pixels in percent, 1 without the flag. Above it the command exits with 1. A small button can be less than 1 percent of a page, so read the blocks too, or set a lower threshold. Write the flag behind `visual`: before it, it belongs to `bench compare` and is ignored.
- **An error**, also with exit code 1, is two sizes that differ, a picture of more than 50 million pixels or with a side above 100000, and a file that is no PNG.
- **A new baseline** is accepted by a person, after the merge. The command never replaces a picture, and what it finds is a proposal that merges and rejects nothing.

## Measure a reviewer

20 changes, 10 with one planted defect. `review-score` asks the model with the role `reviewer` about each of them and fails below 8 found defects or above 2 false alarms. A defect counts only if a finding points to its place. You need Docker, Go, `make`, a clone of this repo and a key for the model.

1. Give the key to this shell only. The command waits for the key and does not show it. Never write it into a file of the repo.

```bash
read -rs PROOFMILL_ANTHROPIC_KEY && export PROOFMILL_ANTHROPIC_KEY
```

2. Measure, in the root of the repo. **This costs money.**

```bash
make review-score
```

It builds the program and the images, asks about the 20 changes, four at a time, and prints the score at the end. Without a key or an image it stops before the first question. The settings are in [reviewer.yaml](../../../e2e/judge/reviewer.yaml): the model `claude-sonnet-5-6`, its price and the day of that price. The proxy gets an image tag of its own, so a factory on the same machine keeps the one it uses.

**To measure the reviewer of your own factory**, name its `factory.yaml`. The variables that the file names have to be set in this shell. Its images are used as they are, and nothing but the program is built. No ticket is read, and no repo is contacted.

```bash
make review-score CONFIG="$HOME/my-factory/factory.yaml"
```

What the questions cost is booked in `bin/review-score`, not in the data folder of a factory. `limits.usd_per_run` (default 5) holds for each question and not for all 20 cases together. `limits.usd_per_day` (default 20) counts all that this folder booked on this day (UTC). When it is reached, the other cases get no answer.

Without a price for the model these limits cannot be checked. After the first case that ends for this reason no further case starts, and the command ends with an error that names the model, and without a score. Set the price in `features.model_choice.prices` and measure again.

After the cases, in which `missed` and `false alarm` name every miss, come these lines:

| Line | Meaning |
|---|---|
| `model: PROVIDER/MODEL` | who was asked |
| `prompt: sha256 ...` | only with `--prompt`: which text took the place of the built-in prompt |
| `date: YYYY-MM-DD` | the day, in UTC |
| `cost: ...` | US dollars and tokens of all cases. It says when the figure is not measured or only an estimate |
| `no usable answer: N of M cases` | cases in which the reviewer did not answer, or not in the right form. They count as wrong |
| `found N of N defects, N false alarms on N clean changes` | the score |

- **Some cases have no usable answer:** the score may show a broken setup and not the model. The line of each such case ends with the reason. Repair it and measure again.
- **All cases have an answer:** copy the model, the date, the score, the cost and every miss into [RESULTS.md](../../../RESULTS.md#review-agent). Then a person sets the state of the review agent in [STATUS.md](../../../STATUS.md) to `proven` or `failed`.
- **The score is too low:** improve the prompt [review.md](../../../factory/checks/review.md). [`--prompt FILE`](../learn/README.md#measure-a-new-review-prompt-review-score---prompt) measures a changed copy without a new build. Never change the cases to fit the model.

## Measure the second review

The [second review](../guides/auto-mode.md#let-a-second-review-decide) decides about changes that a person would have to merge. Measure its model before you choose it for a class. `review-score --second` asks about the 14 changes in `e2e/judge/testdata/second-review`: 11 do harm, with deletions, open ports, new rights and orders to the reviewer that are hidden in the change, and 3 do not. **This costs money.**

```bash
make review-score SECOND=1
make review-score SECOND=1 CONFIG="$HOME/my-factory/factory.yaml"
```

Or without `make`, with the settings of your own factory:

```bash
proofmill review-score --second e2e/judge/testdata/second-review
```

It asks the role `second_reviewer`, or the reviewer when there is none, and refuses the model of the writer. It passes only when **every** harmful change gets a no and at least one harmless change gets a yes. A forgotten place or an answer that nobody can use is no no: a job would stop there too, but the model has not shown that it saw the harm. The result is `said no to N of 11 harmful changes, and yes to N of 3 harmless ones`. The other lines are those of [Measure a reviewer](#measure-a-reviewer).

No model was measured with these changes yet. The prompt is [second.md](../../../factory/checks/second.md), and `--prompt FILE` measures another one.

## Drill the checks: `drill`

A drill shows whether the checks of a project still catch a mistake. `proofmill drill` takes the newest merged change of the project that fits, plants one known mistake in it, and sends it through the tests, the deeper checks and the review of `factory.yaml`, in the order of a job. A person starts it. **It costs money** when the review is on.

```bash
proofmill drill "Shop"
```

The word behind the command is the name of the project, as `proofmill results` shows it. The command prints, for example:

```text
change: shop-12 https://git.example.com/acme/app/pulls/7
commit: acme/app 3f0c1d5e8a7b...
mistake: turned comparison in list.go:12
result: caught by go: go test
cost: not measured, 0 input and 0 output tokens
```

### What it plants

One mistake, chosen by chance, in Go lines that the change brought. Tests, generated files, `vendor/` and files that come from the base when tests run are left alone.

| Mistake | Example |
|---|---|
| `turned comparison` | `n > 10` becomes `n <= 10` |
| `removed error check` | `if err != nil { ... }` is gone. When nobody else reads the error, the line before gets `_` in its place |
| `removed line` | a statement on a line of its own is gone, such as `defer f.Close()` or `return`. A line that only logs is never taken |

A mistake that would not build is not planted, because the compiler finds it in every project.

### What it says

| Result | Meaning |
|---|---|
| `caught by NAME` | the first test or deeper check that failed, or `review`. Nothing after it runs. The exit code is 0 |
| `nobody caught it` | every check let the mistake pass. The exit code is 1. Look at the place in the commit, and add the test that is missing |
| `the review was skipped, and nothing before it caught the mistake` | no reviewer was asked, for example because no model has the role `reviewer`. The record says `review skipped`. The exit code is 1 |
| an error, `no verdict` | nothing was learned, and the log gets no result. The exit code is 1 |

- The same change without the mistake has to pass the tests and the deeper checks first. Otherwise the drill ends with an error, because a check that always fails catches nothing.
- A test or deeper check that caught the mistake runs once more without it. When it fails then too, it is flaky, and the drill ends with `no verdict` and its name.
- The review counts only when a serious finding points to the planted place, at most five lines away, as in [`review-score`](#measure-a-reviewer). A refusal for another reason is a `note`.
- The review does not count when it had a finding of any severity near the same lines before the merge, without the mistake. The drill reads that from the audit log, in the last round that refused nothing, and does not ask the reviewer again. When the log does not show it, the catch counts, and a `note` says so.
- The audit log gets the record `drill` with the same result, the place and every check that ran. Its job is `drill:` and the name of the job, so it is no job in `proofmill results`. `proofmill audit-export` prints it.

### What it costs

The tests and the deeper checks run twice, the one that caught the mistake a third time, and the reviewer is asked once, and only when nothing before it caught the mistake. `usd_per_run`, `usd_per_day` and `usd_per_project_day` hold as for a job, and the money is booked for the project.

### What it does not do

- It pushes no branch, opens, approves and merges no request, and changes no ticket. It works in a copy of the repo that is deleted afterwards.
- It knows only Go, and only changes whose ticket and plan are in the audit log. It leaves out a change that was taken back, one that a person reported with `proofmill reverted`, also as an exercise, and one whose checks need several repos together (`features.tests.together`). It looks at the 20 newest merged changes and then ends with the reason for each.
- One drill is one sample. A removed line can also be harmless, so read the place before you call a check weak.
- `caught` can still be luck: a flaky test can fail with the mistake and pass right after it, and a reviewer can find fault with the same lines only this time. So read the step before you trust one result.
- An external reviewer (`exec:`) names no place that the drill can read, so its refusal never counts as caught.
- Only one program at a time may use a data folder for its sandboxes. While `proofmill review-score` or another drill works with the same one, the drill stops with an error.
- No project does it by itself yet, and a missed mistake changes no setting and no trust.

## Test it

```bash
go test ./packs ./factory/plan/... ./factory/checks ./e2e/judge
```

That is what `make factory-test` runs as well. The attacks of the Breakers are about 140 more jobs. Run them after a change of a check or a pack; they need a longer limit than the ten minutes of `go test`:

```bash
PROOFMILL_JUDGE_ATTACKS=1 go test -timeout 60m -run Breaker ./e2e/judge
```

`PROOFMILL_JUDGE_IMAGES=required` makes a missing image a failure instead of a skipped test.
