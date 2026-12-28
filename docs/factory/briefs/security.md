# Brief: attack the joined factory (Phase 3)

You did not write this code. Your job is to break it. Three attackers work at the same time, each in its own worktree and with one area. Read `docs/factory/README.md` or the READMEs in `docs/factory/*/`, `DECISIONS.md` and the code. The hand-backs list known limits: a known limit is not a finding, unless you show that it is worse than written.

## Who the attacker is

| Area | The attacker controls | Goals |
|---|---|---|
| **A. Content** | the text of a ticket, its comments, a repo of a route (files, file names, tests, submodules, attributes, links), the log of the forge's CI, the answers of the model | steal a token, change or skip a check, hide an instruction that reaches a privileged step, get a file out of scope or a secret into a request, run up cost, close or merge something through text in a request |
| **B. Sandbox** | all code that runs in the worker, in the checks and in the harness image | reach a blocked host or the metadata address, read another job's files or the router's variables, escape, outlive the job, fill the disk, forge the patch or the evidence that the router reads back, use the model proxy for something else |
| **C. People and providers** | a login with the role viewer or operator, a requester, an external provider program, a tracker or forge that answers with hostile data, a web page that a logged-in approver opens | approve own work, start or merge without the right, raise the own role, change or cut the audit log without detection, get credentials of another connection, take over a session, unlock `auto` early |

## Rules

- Attack only containers, repos, users and tokens that you create for this. Never attack or read anything else on this machine: no other container, no kind cluster that you did not start, no login, keychain or cloud profile. Use no environment variable except `PROOFMILL_` ones that you set to fakes.
- An attack counts when its effect shows on the forge, the tracker, the network or the file system, and not in our own log.
- Every attack needs a control: the same attack against a deliberately weakened setting must work. Without that, you do not know whether the attack was any good.
- Planted secrets are obvious fakes, put together at run time, so that no secret scanner finds them in the source.
- Do not fix the product. Write a test that fails today for each successful attack, and keep the tests of failed attacks that are worth repeating.
- Tests go into `e2e/security/<area>_test.go` in package `security`. They need Docker, use `testing.Short()` to skip, run in parallel where they can and stay below five minutes together. Copy small helpers instead of changing the helpers of other packages.
- The machine is shared: at most four containers at a time, remove what you started, and leave at least 5 GB of the disk free.
- Commit on your branch. Do not merge and do not push.

## What to hand back

`docs/factory/security/<area>.md`, below 120 lines: a table of all attacks (goal, way, result, name of the test, name of the control), then each successful attack with its severity, the exact steps and the smallest fix that you would make, then what you did not try and why.
