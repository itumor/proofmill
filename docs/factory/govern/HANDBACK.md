# Hand-back: Govern

Features 11 and 12, autonomy levels, merge decision, web panel. Guide for users: `README.md` here.

## 1. Commit

Branch `claude/ws-govern-0e763d`, on top of `main` at 87fb4daa. Nothing was pushed or merged.
Work that belongs in folders of others is in `lead.patch`:
`git apply docs/factory/govern/lead.patch`.

`e2e/govern` tests the patched program: until the lead applies the patch, the tests build it from a
temporary copy of the tree. So "proven" below means **with `lead.patch`** where the last column says so.

## 2. Features

All end-to-end proofs: `go test -count=1 -v ./e2e/govern` (needs Go, git, Docker).

| Item | Status | Command | Result | Needs `lead.patch` |
|---|---|---|---|---|
| 11 roles: a viewer cannot start, a requester cannot approve their own job, also under another name | proven | `go test -count=1 -v -run 'TestRolesAndForms\|TestApprovals' ./factory/web`, `-run TestPanel ./e2e/govern` | pass | approval pause: yes |
| 11 login: wrong issuer, audience, party, nonce, key, expired, unsigned, changed, public key as secret | proven | `go test -count=1 -v -run TestLogin ./factory/web` | pass, 20 cases with 2 good ones as control | no |
| 11 versioned policy file | proven | `go test -count=1 -v ./factory/gates/policy` | pass | no |
| 12 changed, removed and cut-off records are found against a checkpoint outside | proven | `go test -count=1 -v ./factory/audit` | pass | no |
| 12 export | proven | `go test -count=1 -v -run TestExport ./factory/audit` | pass | no |
| 12 OpenTelemetry into a real collector | proven | `go test -count=1 -v -run TestOpenTelemetryCollector ./e2e/govern` | pass | no |
| 12 a run over its limit is stopped while it runs | proven **with a stub** that reports usage | `go test -count=1 -v -run TestRunOverItsLimitIsStopped ./e2e/govern` | pass, control below the limit ends normally | yes |
| 12 the same with the real model proxy | UNPROVEN | | Run's proxy is not merged; it has to call `audit.Report` | |
| Autonomy: test history unlocks at 20, not at 19; one real revert locks; a protected change never merges | proven | `go test -count=1 -v ./factory/gates/autonomy`, `-run TestAutonomyOnGitea ./e2e/govern` | pass; merges are real ones on Gitea | yes |
| Autonomy: 20 real merges instead of replayed ones | proven once, before the last fixes | `e2e-20-real-merges.txt` | pass, 320 s | yes |
| No real route starts at `auto` | proven | `go test -count=1 -v -run 'TestUnlock\|TestTestRevertsDoNotCount\|TestReplayedTestData' ./factory/gates/autonomy` | pass | no |
| `--unsafe` for sandbox, gates, audit, shown on every page and report | proven | `go test -count=1 -v -run TestUnsafe ./e2e/govern` | pass, control: a safe run shows no warning | yes |
| Panel: forms, hostile text, loopback only | proven | `go test -count=1 -v ./factory/web` | pass | start button: yes |
| Panel by keyboard | UNPROVEN by a test, checked once by hand in a browser | | skip link, visible focus, approve with Enter | |
| `python3 contracts/check.py` | green | | `ok: 13 ports, 8 controls rejected` | |
| `make factory-test` | green, after three red runs | | exit 0 at 19:57, load average 40 to 100. See below | no |
| The lead's `./e2e` with `lead.patch` applied | green | in the patched copy: `go test -count=1 -v ./e2e` | pass, all 12 parts | yes |

**The red runs of `make factory-test`.** All were in `./e2e`, while the other sessions kept the load
average between 60 and 110. Twice Gitea did not start within the 90 seconds of the test. Once the
sandbox left a container behind, which is a real defect in `factory/sandbox` (see 5, Run). That part
then passed alone three times out of three. My branch changes neither `factory/sandbox` nor that test.

**The last full run of `./e2e/govern`** had one failure: my autonomy proof still used a `.txt` file,
which now always needs a person. With a `.md` file it passes. The whole folder was not run again in
one go after that change of one line.

**What is a security boundary now:** the login of the web panel. The role comes from the policy file
on every request. `--role` on the command line is still none: it prevents mistakes only. Whoever has
a shell as the factory's user can read its secrets and write its files. So there is no command to
approve a plan.

**Independent review.** A fresh Breaker found six real defects and six planted ones that my tests
missed. All are fixed (one round of two) and each has a test. I planted 17 defects again: all 17 are
caught. The Breaker's own tests pass, except `TestBreakerSettleAfterReport`: it calls `Settle` once
for two stages, and `Settle` now has to be called after each stage, as `lead.patch` does. No second
Breaker looked at the fixes.

**Defaults I chose:**

- The panel refuses to start without a login in the policy file. Login claim: a verified `email`, or `sub`.
- A requester that the policy file does not name: nobody can approve the job.
- The first answer to a plan is final; a rejected plan needs a changed ticket.
- A machine may merge only documents and program text. YAML, JSON, Terraform, scripts, `.txt`, lock
  files and files without an ending always need a person. This followed from the review: a list of
  dangerous patterns alone had gaps.
- A request also needs a person when its repo has no CI, when no check besides `patch` passed, when a
  check was skipped, when somebody changed the branch, or when the job has several requests.
- "Would not merge" and closed by a person is right, but does not count towards the 20.
- The factory's own merges do not count either. A refused merge is tried three times.
- Trust belongs to one route and one class.
- A model call without a price stops the run. The day of `usd_per_day` is UTC.

## 3. Dependencies and reused code

| Module | Version | Licence | Reason |
|---|---|---|---|
| github.com/coreos/go-oidc/v3 | v3.22.0 | Apache-2.0, has a NOTICE file that must go with the binary | checks login tokens |
| github.com/go-jose/go-jose/v4 | v4.1.8 | Apache-2.0 | needed by go-oidc |
| golang.org/x/oauth2 | v0.37.0 | BSD-3-Clause | was indirect at the same version, is direct now |

I read the licence files in the module cache. No code was copied. Test images: Gitea as in the
skeleton test, `otel/opentelemetry-collector:0.142.0` (Apache-2.0 project).

## 4. Unproven, and known limits

- Real usage from the model proxy: needs Run's proxy. No variable is missing.
- Merging through Connect's Gitea adapter ran once, in a scratch copy with its commit be09b794. GitHub
  and GitLab were not tried by me.
- Real login providers: only the test provider in `e2e/govern/op` was used.
- `--unsafe` with the sandbox off: the factory allows it and warns, but no provider for running
  without a sandbox exists, so such a run stops.
- Protected changes are found by patterns. A deletion hidden in ordinary code is not found that way.
- A class that an overlay adds has no pattern: it counts only when the plan names it.
- A provider that returns no usage at all counts as free.
- Two programs that start with a new policy file in the same moment can both record it.
- Panel sessions end at a restart. Every page reads the whole log.

## 5. Changes needed in folders of others

**Lead**

1. Apply `lead.patch`: `--unsafe`, warnings, approval pause, live limits, `Opened.Patch`, levels
   `shadow` and `auto`, `./e2e/...` in `make factory-test`. It overlaps with `learn-core.patch` in
   `GNUmakefile`, `config.go`, `ports.go` and the router: combine them by hand.
2. `STATUS.md`, `DECISIONS.md` (D8, on `--unsafe` and `--role`) and the example config are stale after that.
3. List the three modules above in the dependency overview and ship the NOTICE of go-oidc.
4. `contracts/gates.json` has only `authorize`. The Go field is `policy`, the contract says
   `policy_version`. `Approved` and `Opened` have no verb there.
5. `make demo-clean` removes the test containers of all sessions, because it goes by a shared label.

**Run**

1. The proxy calls `audit.Report(ctx, role, model, usage)` after each answer, with the context that
   `Sandbox.Run` got. An error means: answer no further call of this run.
2. `factory/sandbox/docker.go` can leave a container behind on a busy machine: the time limit can end
   before Docker has created it. Seen once; cause and fix are in the shared note `govern-sandbox-race.md`.
3. If `max_sessions` changes: a waiting ticket must still run again after its approval.

**Learn**

1. `factory/provider/provider.go:47` does not build for Windows (`Setpgid`, `syscall.Kill`). This was so before.
2. `undo` should call `autonomy.Revert`, so that a real revert locks the class.
