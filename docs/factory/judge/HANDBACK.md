# Hand-back: Judge

Branch `claude/ws-judge-0560e0`. Features 2, 6, 7, 8 and the packs for go, node, python, terraform, helm and ansible.

## 1. Commit

`44c55997` holds the last change of code; the commit after it only fills in this file. Local `main` at `983c840f` is merged into the branch, as `WORKSTREAMS.md` allows. Nothing was pushed, and nothing was merged into `main`.

To undo: revert the merge into `main`, or set `on: false` for `tests`, `review_agent` and `deeper_checks` in `factory.yaml` (`plan` cannot be off). Then run `proofmill doctor` and `make factory-test`.

## 2. Features

Run the commands from the root of the repo. They need Docker and the images from `proofmill packs images`. `PROOFMILL_JUDGE_IMAGES=required` turns a missing image into a failure. `A=1` below stands for `PROOFMILL_JUDGE_ATTACKS=1`, which adds the long suite of the Breakers; without it those tests are skipped.

| Item | State | Test | Result |
|---|---|---|---|
| 2 A plan without checks, or whose checks cannot fail, is refused | proven | `A=1 go test ./e2e/judge -run 'TestPlan$\|TestBreakerPlanChecks'` | ok, 6 and 17 cases |
| 2 The class comes from plan and patch, the stricter one wins | proven | `A=1 go test ./e2e/judge -run 'TestClass\|TestBreakerClass'` | ok, 7, 40 and 4 cases, 6 lines that must not raise the class |
| 2 A protected class waits for a person | proven with a gate of the test bench | `go test ./e2e/judge -run 'TestPlan$'` | ok. The real gate is Govern's, so the pair is not proven. |
| 2 The router checks the class itself, also with deeper checks off | proven only with my core patch | `sh e2e/judge/core.sh -run TestCoreClass -v` | ok, 4 cases |
| 6 A planted bug is repaired, original tests are restored, an impossible one stops at the limit, off switch | proven | `A=1 go test -timeout 60m ./e2e/judge -run 'TestTests\|TestVanishedTests\|TestBreaker(Go\|Node\|Python\|Legit)$'` | ok |
| 6 CI logs go back to the worker within `repair_rounds` | proven only with my core patch and a forge of the test bench | `sh e2e/judge/core.sh -run TestCoreCI -v` | ok, 4 cases |
| 7 Review: fresh session, other model, ticket and diff only, off switch | proven with a stub model | `go test ./e2e/judge -run 'TestReview$'` | ok, 10 cases |
| 7 Scoring: the good stub is accepted (10 of 10, no false alarm), always approve (0 of 10) and always complain (10 false alarms) are rejected | proven | `go test ./e2e/judge -run TestReviewScore` | ok |
| 7 A real model finds 8 of 10 with at most 2 false alarms | **UNPROVEN** | `proofmill review-score e2e/judge/testdata/review` | No `PROOFMILL_` variable is set, see 4 |
| 8 A change that edits its own check is judged by the old check, off switch | proven | `go test ./e2e/judge -run TestDeeper` | ok, 9 cases |
| 8 Policy, infrastructure plan, manifests, browser and security scan hold against attacks | proven | `A=1 go test -timeout 60m ./e2e/judge -run 'TestBreaker(Attacks\|Controls\|LegitDeeper\|ScannerBlind)'` | ok, with the limits below |
| Packs: for each of the six, a good change passes, a bad test and a bad check fail | proven | `go test ./packs ./e2e/judge -run 'TestPacks'` | ok, 18 cases |
| `tofu plan` with a cloud provider | **UNPROVEN** | none | Needs an image with a provider mirror. The proofs use the provider that is built in. |
| Gates | green | `make factory-test` and `python3 contracts/check.py` | exit 0 (`e2e/judge` took 357 s at a load of about 80); `ok: 13 ports, 8 controls rejected` |

Three fresh Breakers attacked the work. The first two found about 95 forms of attack that passed (31 are lines with a too weak class, 14 are checks that cannot fail) and 22 normal changes that were refused; the third looked at the fixes and found 8 and 13 more. After the two fixer rounds that the rules allow, everything they found is closed or is one of the known limits. Their attacks are in `e2e/judge/breaker_*_test.go`. Nobody attacked the second round of fixes.

Known limits (the full list is in [README.md](README.md)): code written to deceive its own test runner; test helpers in folders with an unusual name; an equal finding that takes the place of an old one in the same file; a chart that behaves differently for another release name. Except for the unusual folder names, the suite runs an example of each and only logs the outcome.

The long suite ran in parts, side by side. After its last full run only `packs/go/gosec.sh` changed, and the Go cases ran again on that version (27 passed, 0 failed).

## 3. New dependencies and reused code

No Go module was added or changed; `golang.org/x/text` and `gopkg.in/yaml.v3` were direct dependencies already. No code of others was copied. These programs run as separate processes in containers without network, pinned by digest in `packs/images.yaml`. The two local images have a version tag only:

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

1. **Router core (lead):** apply `core-changes.patch` (applied, and removed since), made for `main` at `983c840f`. It holds the class of the patch in the router, CI logs back to the worker as a second commit on the same branch (no force push), and `/work/job/guide.md` with the text of the packs for the writer. After that, remove the build tag in `e2e/judge/core_test.go` and delete the patch and `core.sh`. Until then the product itself does not do those three things.
2. **Govern:** nothing to change. `auto` must keep counting only `passed`. My checks use `skipped` for "a person has to look".
3. **Run:** a harness for the roles `planner` and `reviewer`. It gets the job in `PROMPT.md` and writes `plan.json` or `review.json`.
4. **`doctor` (lead):** could list missing images with `packs images`.
5. **`make factory-test` (lead):** it now runs `e2e/judge` too. On a busy machine that can come near the ten minutes that `go test` allows for one package; `-timeout 30m` in `GNUmakefile` is safer.
6. **Documents (lead):** rows for section 3 in `THIRD_PARTY.md`, an entry in `CHANGELOG.md`, features 2, 6, 7 and 8 in `STATUS.md`.

## Defaults I chose

- OpenTofu instead of Terraform.
- The reviewer does not see the plan. It sees the ticket and the diff.
- A person's plan with a class that is too weak is refused, not corrected. A model's plan is corrected.
- A missing reviewer is `skipped`, but an error when `review_agent` is written in `factory.yaml`.
- A resource or volume may go away only if a plan of class `data_deletion` names it in the scope.
- Edits of existing tests are never used for judging. The request lists them for a person.
- A page that loads a file from another host is a finding.
