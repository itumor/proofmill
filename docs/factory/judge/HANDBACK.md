# Hand-back: Judge

Branch `claude/ws-judge-0560e0`, commit: see 1. Features 2, 6, 7, 8 and the packs for go, node, python, terraform, helm and ansible.

## 1. Commit

`@COMMIT@` on `claude/ws-judge-0560e0`, based on `3241d912`. Nothing was pushed or merged. It merges into `main` at `98f0ecf7` without a conflict.

To undo: revert the merge, or set `on: false` for `tests`, `review_agent` and `deeper_checks` in `factory.yaml` (`plan` cannot be off). Then run `proofmill doctor` and `make factory-test`.

## 2. Features

All commands run from the root of the repo. They need Docker and the images from `proofmill packs images`. `PROOFMILL_JUDGE_IMAGES=required` turns a missing image into a failure.

| Item | State | Test | Result |
|---|---|---|---|
| 2 Plan without checks, or with checks that cannot fail, is refused | proven | `go test ./e2e/judge -run 'TestPlan$\|TestBreakerPlanChecks'` | @R@ |
| 2 Class comes from plan and patch, the stricter one wins | proven | `go test ./e2e/judge -run 'TestClassOfThePatch\|TestBreakerClass'` | @R@ |
| 2 Protected class waits for a person | proven with a gate of the test bench | `go test ./e2e/judge -run 'TestPlan$'` | @R@. The real gate is Govern's. |
| 2 Class check in the router, also with deeper checks off | proven only with my core patch | `sh e2e/judge/core.sh -run TestCoreClass -v` | @R@ |
| 6 A planted bug is repaired, original tests are restored, an impossible one stops at the limit, off switch | proven | `go test ./e2e/judge -run 'TestTests\|TestVanishedTests\|TestBreaker(Go\|Node\|Python\|Legit)$'` | @R@ |
| 6 CI logs go back to the worker within `repair_rounds` | proven only with my core patch and a forge of the test bench | `sh e2e/judge/core.sh -run TestCoreCI -v` | @R@ |
| 7 Review runner, fresh session, other model, ticket and diff only, off switch | proven | `go test ./e2e/judge -run 'TestReview$'` | @R@ |
| 7 Scoring: the good stub passes, always approve and always complain fail | proven | `go test ./e2e/judge -run TestReviewScore` | @R@ |
| 7 A real model finds 8 of 10 with at most 2 false alarms | **UNPROVEN** | `proofmill review-score e2e/judge/testdata/review` | No `PROOFMILL_` variable is set. See 4. |
| 8 A change that edits its own check is judged by the old check, off switch | proven | `go test ./e2e/judge -run TestDeeper` | @R@ |
| 8 Policy, infrastructure plan, manifests, browser, security scan against attacks | proven | `go test ./e2e/judge -run 'TestBreaker(Attacks\|Controls\|LegitDeeper\|ScannerBlind)'` | @R@ |
| Packs: a good change passes, a bad test and a bad check fail, for all six | proven | `go test ./packs ./e2e/judge -run 'TestPacks'` | @R@ |
| Terraform `plan` with a cloud provider | **UNPROVEN** | none | Needs an image with a provider mirror. The proofs use the provider that is built in. |
| Gates | @GATES@ | `make factory-test`, `python3 contracts/check.py` | @GR@ |

Breakers: three fresh ones. The first two got 45 of 58 attacks and 22 of 32 normal changes wrong side up, so about 67 holes. All are closed, except the limits below. Their tests are in `e2e/judge/breaker_*_test.go`.

Known limits (also in [README.md](README.md)): code written to deceive its own test runner; helpers of tests in folders with an unusual name; an equal finding that takes the place of an old one in the same file; a chart that behaves differently for another release name.

## 3. New dependencies and reused code

No Go module was added or changed; `golang.org/x/text` and `gopkg.in/yaml.v3` were direct dependencies already. No code of others was copied. These programs run as separate processes in containers without network, pinned by digest in `packs/images.yaml`:

| Program | Licence | Why |
|---|---|---|
| conftest 0.71.1 | Apache-2.0 | policy |
| OpenTofu 1.10.7 | MPL-2.0 | infrastructure plan; Terraform itself is under the BUSL |
| gitleaks 8.30.1 | MIT | secret scan |
| gosec 2.31.0 | Apache-2.0 | security scan for Go |
| bandit 1.9.4, in the local image `proofmill/bandit` | Apache-2.0; its packages are Apache-2.0, MIT and BSD-2-Clause | security scan for Python |
| ansible-lint 0.79.60 image | image: MIT, read on its main branch because the tag has no licence file; ansible-core in it: GPL-3.0-or-later | Ansible. It is only run, never linked or shipped. |
| helm 3.17.3 | Apache-2.0 | charts |
| Playwright 1.66.1, in the local image `proofmill/browser` | Apache-2.0; greenlet: MIT and PSF-2.0 | browser test |
| golang, node and python images | BSD-3-Clause, MIT, PSF-2.0 | tests |

The two local images are built from `packs/images/Dockerfile`. They exist on this machine only.

## 4. Unproven, and what is missing

- **Real reviewer:** a model key. Suggested name `PROOFMILL_REVIEWER_KEY`, used as `models.reviewer.key: env:PROOFMILL_REVIEWER_KEY`, plus Run's harness for the role `reviewer`.
- **Plan written by a real model:** the same for the role `planner`. Proven with a stub only.
- **Cloud providers in `tofu plan`:** an image with a provider mirror. The check says `skipped` without one.
- **CI logs from a real forge:** Connect's `Forge.State` with `CI`, `CILog` and `Head`.

## 5. Changes I need in folders of others

1. **Router core (lead):** [core-changes-main.patch](core-changes-main.patch) for `main` at `98f0ecf7`, or [core-changes.patch](core-changes.patch) for `3241d912`. It holds the class of the patch in the router, CI logs back to the worker as a second commit on the same branch (no force push), and `/work/job/guide.md` with the text of the packs for the writer. After that, remove the build tag in `e2e/judge/core_test.go` and delete both patches and `core.sh`. Until then, features 2 and 6 are complete only in the tests.
2. **Govern:** nothing to change. `auto` must keep counting only `passed`. My checks use `skipped` for "a person has to look".
3. **Run:** a harness for the roles `planner` and `reviewer`. It gets the job in `PROMPT.md` and writes `plan.json` or `review.json`.
4. **`doctor` (lead):** could list missing images with `packs images`.
5. **Documents (lead):** rows for section 3 in `THIRD_PARTY.md`, an entry in `CHANGELOG.md`, features 2, 6, 7 and 8 in `STATUS.md`.

## Defaults I chose

- OpenTofu instead of Terraform.
- The reviewer does not see the plan. It sees the ticket and the diff.
- A person's plan with a class that is too weak is refused, not corrected. A model's plan is corrected.
- A missing reviewer is `skipped`, but an error when `review_agent` is written in `factory.yaml`.
- A resource or volume may go away only if a plan of class `data_deletion` names it in the scope.
- Edits of existing tests are never used for judging. The request lists them for a person.
- A page that loads a file from another host is a finding.
