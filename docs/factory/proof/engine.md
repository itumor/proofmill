# Engine: parallel jobs, sandbox, models, self-host, upgrade

Branch `claude/proof-engine-0f3af4`. Real servers: Gitea 1.24 as tracker with numbered issues and as forge, Docker 29,
kind with its own network plugin and gVisor. Five agents worked as users, one more as an attacker with only
the docs and the program.

## Claims

| Claim | What was done | What was seen | Control | Result |
|---|---|---|---|---|
| No job lost, none delivered or paid twice, right places in `open_requests` | `TestCrashWithNumberedTickets`: 3 issues in 2 projects, both with a number 1, two places, `kill -9` before and after push, request and label | 3 rounds, 3 requests, right branches each time | the same test on a copy whose router ignores finished work: without a kill green, with a kill after the push or before the request red (a branch without its request) | proven |
| The same with ticket files, 6 jobs, edits, other people, failing CI, forge away | `TestCrash*`, `TestManyEditsAndOutages`, `TestForgeAway` and 5 more | all green | each has its own | proven |
| One writer for each area, second run refused, leases, long job past its lease | `TestOneWriterPerArea`, `TestSecondRouterStopAndRole`, `TestLongJob` (6 minutes) | as written | areas off: both write | proven |
| An approved plan is not asked or paid twice | unit tests with label, limit and stop | was planned again | old code fails | fixed |
| A forge, Docker or model that is away is no failed try | `TestAnOutageIsNoTry` | counted before | old code fails | fixed |
| Docker: only the proxy leads out, no secrets, no host files, limits, nothing left | `TestSandboxDocker`, a probe of every way out | only the allowed host answers | an ordinary container is open in 16 of them | proven |
| Kubernetes and gVisor there: the same | `TestSandboxKubernetes`, `TestGuardFailsInAnOpenCluster` | the same | ordinary pod is open; guard fails in an open cluster | proven |
| A second network policy opens no second way out | policy with one address for the workers, on kind | the worker reached it | without the policy: closed | fixed |
| After a kill the next run removes workers, proxies, networks and policies | `kill -9` on Docker, Compose and kind | gone within a second of the next run; copies of the repos stayed in the temporary folder, until `f60a2043` | they still ran before it; the old code leaves `proofmill-job-...` | fixed |
| gVisor with plain Docker | `TestSandboxDocker` with `runtime: gvisor` in a privileged `docker:dind` of our own, arm64 | all 6 parts, kernel `4.19.0-gvisor`; without runsc `doctor` names it and no job starts | `runtime: default`: kernel `7.0.14-linuxkit` | proven |
| Planner, writer and reviewer in one job, harness OpenCode and Codex, each API | `TestPlannerWriterAndReviewerInOneJob`, `TestJobWithHarness`, `TestHarness` with stub models | requests with evidence | a review that says no gives none | proven |
| Limits of a run and a day stop a harness between two calls | `TestALimitStopsAHarnessBetweenTwoCalls` | stopped, reason in the result | no meter: stopped too | proven |
| One whole job with a real small model | Qwen3 1.7B (Apache-2.0) in a llama.cpp container, harness OpenCode, tickets on Gitea: twice from the planner, once with the plan in the ticket, once with prices | writer and reviewer each called their own model name; 23 and 29 calls, in our audit log exactly the tokens that the server counted (173,974 in, 791 out); the limit stopped the job after one call and named itself | without a price the same job went on for 23 calls | path, usage and limit proven; a request is UNPROVEN, see below |
| Compose: job, stop, kill, `down`, volume, rights, two tags of the image | by hand on Gitea issues | one request each, `audit verify` valid | `down -v` removes the volume, wrong hash fails | proven |
| Compose without internet | `TestComposeWithoutInternet` | job done | a call to another host is seen and fails | proven |
| Chart: job, `Forbid`, limits, refused secrets, upgrade, rollback, uninstall keeps the volume | by hand on kind, `TestChart` | issue to request in 43 s | issue without label untouched | proven |
| Every command of upgrade, air-gapped, publish and Self-host | run as written | several did not work, see below | | fixed |
| Release: same bytes twice, sums, signature | two real builds in two clones, the second with another language, time zone, umask, `tar.umask` and `core.autocrlf` | all 11 files the same, one signature fits both, Helm accepts the chart, the program starts as `proofmill` | a changed program and a changed list are refused by the check in the guide | fixed |
| Upgrade from layout 1 and back | jobs with the build `6dc48e77` (layout 1), then with `a17b0076` (layout 2), and back with the copy | no second request in either direction, `audit verify` says `valid`, a kill during the copy recovers | going back without the folder step: the old build works on with old state and says nothing (the guide says so now) | fixed; `helm rollback` with a changed layout UNPROVEN |

## Mistakes

| What a user saw | Commit | Test |
|---|---|---|
| Three outages of the forge and a ticket was given up; workers of another route stayed after a kill; Ctrl-C also reached the docker command; the output of workers stayed in Docker's logs; `audit checkpoint` in the wrong folder said all was well; a second upgrade made no new copy | `6d042591` | `TestAnOutageIsNoTry`, `TestLeftoversOfAnotherRoute`, `TestCtrlCDoesNotReachDocker`, `TestDockerKeepsNoOutput`, `TestCheckpointNeedsALog`, `TestASecondUpgradeCopiesAgain` |
| A model server that broke off looked like a finished answer, and the reason of a refused call was lost | `b053197b` | `factory/proxy/broken_test.go` |
| Approve a plan, then a new label or limit: planned, paid and asked again | `7da9899d` | `factory/router/waiting_test.go` |
| `doctor` was content with Docker 27, a missing network, no gVisor, a reviewer with the writer's model; Compose ran proxies of another release | `be9d5627` | `TestReady`, `TestDoctorComparesTheModels`, `TestProxyImageOfTheRelease` |
| Tests of one worktree used the image of another | `83b55b3f` | the image is named by its ID |
| `scripts/release.sh` was not executable; Helm refused the chart; the tag command signed with GPG; a failed build blocked the next | `2cf9c7e3` | `TestRelease` |
| Kubernetes: a worker with a process in the background lost its work after ten minutes; another policy opened a way out; "did not start in time" without a reason; `<nil>` in `doctor` | `5e151a2d` | `TestSandboxKubernetes`, `TestAnotherPolicyOpensTheWay`, `TestWhyAPodDidNotStart` |
| `SHA256SUMS` and the chart differed with the language and the git settings of the machine; the quickstart did not start offline although its images were there; a copy that failed on a full disk stayed | `d0478746` | `TestRelease`, `TestQuickstartOffline`, `TestAFailedCopyStopsTheUpgrade` |
| "no problems found" with a model server that does not exist | `53f8835b` | `TestDoctorSaysWhatItDidNotAsk` |
| A killed `run` left its copies of the repos in the temporary folder of the machine for ever | `f60a2043` | `TestTheNextRunRemovesTheCopies`, `TestCrashWithNumberedTickets` |
| Two mistakes that this branch had made itself, found by its own last rerun: a stopped job left its plan behind although the plan stood in the ticket; a free model call answered 502 to a client that only closed its sending side | `6b79c9e0` | `TestSecondRouterStopAndRole`, `TestSandboxModelProxy` (both unchanged), `TestAClientThatOnlyListensGetsItsAnswer` |
| `doctor` was content with a data folder that no run accepts; more tickets than `parallel` waited 30 seconds for a free place; a model address without `http://` was called missing (all three found by the attacker) | `9b70b563` | `TestDoctorLooksAtTheDataFolder`, `TestAFreePlaceIsFilledSoon`, `TestAWrongAddressIsExplained` |
| A downloaded `proofmill_0.1.0_linux_amd64` started as Sortie; `ca_file` was looked up in the current folder | `6d911ea0` | `TestNameOfTheProgram`, `TestCAFileIsNextToTheConfig` |

Each test failed on the old code first, except `TestTheFolderIsFreeAfterARun` and `TestRefusedCallsAreExplained`,
which came with their fix. Commit `c33c5cc5` says that a misspelled sandbox setting was ignored. That was wrong, the config refused
it already; `6d911ea0` takes the second check back and keeps the one for ports.

## Choices

- A kill between "new label on" and "old label off" leaves both on the ticket. Sortie chose this order on purpose: the
  ticket counts as in review and is not taken again. Written down, not changed.
- After a change of labels or repos of a route only finished work comes along, not waiting plans. Written down.

## Not proven, and known limits

- No job with the small model reached a request: it wrote no plan and no review that can be used. Each time the job ended with
  that reason. Requests are proven with stub models only.
- Not tried with a real server: a wrong address, a wrong model name, a context that is too small, a stop in the middle of an
  answer. `doctor` calls no model server and says so now. A failed job leaves no comment on the ticket.
- Only names are compared for "the reviewer uses another model": one model under two names passes.
- OpenCode and Codex hear of a context of 200,000 tokens for every model. A small model says no itself.
- `ca_file` does not exist for model servers. `usd_per_run` starts anew after a kill.
- A Kubernetes policy of another kind (Cilium, Calico) is not seen by the new check. Other plugins than kind's: UNPROVEN.
- The panel has no service in Compose, so `plan_approval` cannot be used there. The chart has it as an option.
- The attacker had no Docker slot, so it attacked the sandbox only through an own provider. `e2e/security` attacks the real one.
- Data of unreleased builds between layout 1 and 2 with numbers as keys is not converted.
- gVisor on a real Linux host and on amd64, and its limits of time and processes: UNPROVEN.
- Real Bedrock and Vertex, paid models, a Linux host with systemd: UNPROVEN, no keys or machine here.

## Show it again

```bash
go test ./factory/... && go vet ./cmd/sortie ./factory/... ./e2e/...
```

```bash
scripts/slot.sh docker go test -count=1 -timeout 25m -v -run 'Crash|Sandbox|Writer|Router|Job|Harness|Compose|Forge' ./e2e/run ./e2e/security
```

```bash
e2e/run/cluster.sh up /tmp/k && PROOFMILL_RUN_KUBECONFIG=/tmp/k scripts/slot.sh big go test -count=1 -v -run 'Kubernetes|Guard|Chart' ./e2e/run; e2e/run/cluster.sh down /tmp/k
```
