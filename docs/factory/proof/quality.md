# Quality: plan, tests and fixes, review, deeper checks, all packs

Branch `claude/proof-quality-577614`. Everything ran in containers of this machine: a real Gitea with
numbered issues, the program `bin/proofmill`, a scripted worker, the pinned images of the packs.

The short of it: the checks worked on small, flat samples and much worse on repos as people have
them. Before the fixes, 11 of 12 planted defects got through in such repos, and 10 of 41 correct
changes were refused. A fresh attacker with only the docs and the program then opened 32 more bad
requests, and a review of the fixes found 11 more gaps, of which 10 are fixed. What is fixed and what stays a limit is below.

## Claims

| Claim | What was done | What was seen | Control | Result |
|---|---|---|---|---|
| A numbered ticket becomes one request, each pack | `TestNumberedTicketToRequest`: 6 repos on Gitea, issues 1 to 3 in each | the good change opens one request that names its ticket; a second run opens no other | bug and bad style in the same repo: no request, stopped by exactly `go: go test`, `helm: rendered manifests` and so on | proven |
| Feedback reaches the writer | a worker that only gets it right after it reads the failed check | request after the repair | a worker that ignores it ends with the last round | proven |
| `limits.repair_rounds` counts right, default 2 | a worker that is right on its second try, one that never is, and no setting | 2 tries, 3 tries, and the default is 2 repairs | - | proven |
| CI of the forge counts | commit statuses on Gitea: late success, and red | late success opens; red goes back as feedback and ends with "no repair round is left" | same change without CI opens | proven |
| Ordinary changes get through | `TestOrdinaryChanges`: 51 correct changes, at least 5 for each pack | all open, and every check that could judge did | on the code before, 10 of the first 41 were refused; 6 of the last 10 failed on the first version of the fixes | fixed |
| Planted defects are stopped | `TestDefectsInRealRepos`: 29 defects in monorepos, red suites, values for environments | each stopped by the named check, or marked for a person where nothing can judge it | on the code before, 11 of the first 12 and all 17 later ones got through or were called "passed" | fixed |
| A test that passed before must still pass | silenced by `TestMain`, by a filter, by `os.Exit`, in a red suite | refused | see mistakes 2 and 9 | fixed |
| A check of a plan has to be able to fail | `true`, `\|\| true`, pipes, `test -d .`, `test -f` of an old file | refused, or `skipped` when only an empty folder stops it | `sh -n times.sh` counts | fixed |
| Risk class from names and lines | unit tests and jobs for each class; attacker | a softer class is refused, a protected one waits for a yes | the same change with the right class opens | fixed |
| Worker cannot change packs, `.proofmill/`, existing tests, settings of test tools | `TestTests`, `TestChecksOfARepo`, Breakers | judged with the files of the base, named as `changed tests: skipped` | without `restore` the edit works | proven |
| Checks of a repo: `restore`, exit code 4, only new findings, steps after the first see only the output, first failure stops the round | `TestChecksOfARepo` | as written | each with its opposite | proven |
| Attacks of the Breakers | `PROOFMILL_JUDGE_ATTACKS=1` | 175 attacks and controls, 0 failed | their own controls | proven |
| Review sees ticket and diff only, needs another model, can have another role | stub models in `TestReview`, `TestReviewerWithAnotherName` | a finding stops the job and goes back; an approval opens | a reviewer with the writer's model is refused | proven |
| `review-score` measures a reviewer | three stub reviewers on the 20 changes | exact counts, exit code 1 below the line | always yes and always no both fail | proven |
| Quality of the review with a real model | - | - | - | UNPROVEN |
| `packs images`, `packs settings`, own pack beside `factory.yaml`, images by name | by hand with the program, from the docs | as written | unknown pack, broken pack, unknown setting: error with the name | proven |
| `doctor` finds what stops every job | unusable pack, plan off, reviewer without or with the writer's model | reported, exit code 1 | a good file says "no problems found" | fixed |
| Python with pytest in the image | `TestPytest` with a throwaway image | one project, two projects, one inside the other: all tests of each run | a bug in one of two projects | fixed |
| Terraform with a real cloud provider | only without: `skipped` | - | - | UNPROVEN |

## Mistakes, all fixed

| # | What a user would have seen | Commit | Test |
|---|---|---|---|
| 1 | A repo with a Go module in a subfolder or a workspace, Python tests without `__init__.py`, playbooks in a folder: nothing was tested, and a bug got a request; or every correct change was refused | `126e4110` | `TestDefectsInRealRepos`, `TestOrdinaryChanges` |
| 2 | A suite that was red before: a change could break a test and repair another, and the count stayed the same | `126e4110` | `TestLost`, "one test repaired and another one broken" |
| 3 | `envs/test/main.tf` or `values.test.yaml` counted as a test, so the job judged the old settings | `126e4110` | `TestEnvironmentIsNoTest` |
| 4 | Helm and Terraform looked at the default values only: a privileged container or a lost queue in production passed | `126e4110`, `5f95c655` | `TestDefectsInRealRepos` helm and terraform |
| 5 | `doctor` said "no problems found" for a file with which every job fails, and `doctor --offline` ignored its flag | `54af0830` | `TestDoctorFindsWhatNoJobSurvives`, `TestFlagsAfterTheCommand` |
| 6 | A reviewer that is configured and unusable was reported as "no model has the role", and the request opened without a review | `a7c17ed2` | `TestBrokenReviewerIsNoMissingOne` |
| 7 | Go code that reads or writes a file, a Python test with `/tmp`, and the first Terraform folder with a cloud provider were refused | `124f8218` | `TestOrdinaryChanges` |
| 8 | `make factory-test` did not run the tests of the packs | `931792db` | the target itself |
| 9 | A new test file could switch the old tests off (`-test.run` in `TestMain`) or hide a failure (`os.Exit(0)`), and a new test that never ran was "passed" | `5f95c655` | `TestDefectsInRealRepos` go and node |
| 10 | Tests of `backend/` in a Python monorepo, and files named `*_test.py`, never ran | `5f95c655` | `TestDefectsInRealRepos` python |
| 11 | Broken TypeScript and JSX had "node syntax: passed" | `5f95c655` | `TestDefectsInRealRepos` node |
| 12 | `test -f old-file` as the only check of a plan was a proof | `5f95c655` | `TestCheckWithoutContent` |
| 13 | A public bucket, a policy for `"*"`, `*.jenkinsfile` and git hooks were class `code` | `5f95c655` | `TestOfPatch` |
| 14 | (From the review of fix 9 and 10.) A test named after a port, a tests folder that became a package or a script `smoke_test.py` was a reason to refuse; one silenced test among thousands was not | `9c96123a` | `TestLostOnlyWhatWasStable`, `TestPassedNames`, `TestOrdinaryChanges` |

## Not proven, and what it needs

- **How good a real reviewer is.** It needs a second model with a key in `models.reviewer.key`, and then `proofmill review-score e2e/judge/testdata/review`.
- **Quality of a model in real jobs.** `proofmill results` shows calls and cost for each role and model. Real-run quality per model is still measured only by `review-score`, on planted defects and for a reviewer.
- **Terraform plans with a cloud provider.** The image has none, so the check says `skipped`. It needs an image with the provider and a test account.
- **A second attacker on the final code.** The attacker worked on the state before `5f95c655`. Its findings became tests by kind; its 129 cases did not run again one by one. After it came only a code review. Not closed: a new test that replaces an assert function, a check that a person writes too weak, a Dockerfile with root and port 22 as class `code`.

## Limits that stay

- Code or a new test file that is written to deceive can replace an assert function or print a false result. The review and the person who merges are there for that.
- Go tests are compared without their package: a new package with a test of the same name can hide one that a new file switched off.
- A person can write a weak check. `sh -n times.sh` proves the syntax and no more.
- Tests for pytest need an image with pytest. Without it they are `skipped`, and a new test file that imports it fails.
- React, Vue and Svelte files make the syntax check `skipped`, so such a change never merges by itself without a check of the repo.
- If the CI of the forge is red on the default branch already, every job uses up its repair rounds. Nothing compares it with the base.
- A GitLab pipeline with the state `skipped` counts as failed. That is written in a test on purpose.
- A new file that `.gitignore` names is not in the patch, and nobody says so.
- Deleting code together with its tests, or moving a package with its tests, needs a person first.

## Show it again

Last run, on the final code: `e2e/judge` in full with the attacks and the Gitea jobs, `TestContent` of
`e2e/security`, `e2e` (skeleton), `TestAutonomyOnGitea`, all unit tests of the factory, `go vet`: no failure.

```bash
export GOFLAGS=-p=3 PROOFMILL_JUDGE_IMAGES=required
go test ./packs ./factory/plan/... ./factory/checks ./factory/cli
```

```bash
scripts/slot.sh docker go test -count=1 -timeout 60m ./e2e/judge
```

```bash
PROOFMILL_JUDGE_ATTACKS=1 scripts/slot.sh docker go test -count=1 -timeout 60m -run Breaker ./e2e/judge
```

`TestPytest` needs an image with pytest: `FROM python:3.12-slim`, `RUN pip install pytest==8.4.1`, and its name in `PROOFMILL_JUDGE_PYTEST`.
