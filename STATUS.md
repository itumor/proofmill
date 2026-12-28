# Status

| Phase | State |
|---|---|
| 0. Prove the base | **done**: Sortie is the base (D1 in `DECISIONS.md`) |
| 1. Walking skeleton | **done**: `make demo` runs the path through Sortie's orchestrator |
| 2. Five workstreams | **done**: Connect, Run, Judge, Govern and Learn are joined |
| 3. Join and attack | nearly done: whole jobs between trackers and forges are proven; three attackers found 23 holes, all answered (`docs/factory/security`); a fourth attacks the crash safety |
| 4. Prove autonomy | waits for a model key. The exam is being written |
| 5. Usable by strangers | nearly done: README, guides, release build, upgrade guide; a fresh agent tests the quickstart |

Next step: take in the crash attacker, the exam and the stranger's report. Then ask for a model key.

Commands: `make factory-test` (ours, needs Docker), `make test` (Sortie and ours; run it in a Linux container, because some of Sortie's own tests fail on macOS), `make demo`, `make demo-clean`, `python3 contracts/check.py`.

States: `todo`, `working`, `proven`, `failed`, `UNPROVEN`. `proven` means: a separate Breaker attacked it, the proof has a control that must fail, and the lead ran it again on the joined code. "Live" means a real service on the internet. Test names are below `e2e/` unless a package is named.

| # | Feature | State | Proof | Not proven, and what it needs |
|---|---|---|---|---|
| 1 | Queue intake | proven | `connect` TestSameEventThreeTimes, TestWebhookAndSchedule, TestIntakeSettings, TestATrackerThatRefusesIsAskedPolitely | Live services: variables in `docs/factory/connect/README.md`, then `connect` TestLive |
| 2 | Plan step | proven | `judge` TestPlan, TestBreakerPlanChecks, TestCoreClass; `run` TestPlannerWriterAndReviewerInOneJob with a stub model | A real model as planner: a model key |
| 3 | Parallel agents | working | `run` TestCrashWithSixJobs, TestCrashWhilePublishing, TestOneWriterPerArea, TestCrashAndOtherPeople, TestCIAfterCrash | A fresh attacker works on the newest crash code |
| 4 | Sandbox | proven | `run` TestSandboxDocker, TestSandboxKubernetes (kind, also with gVisor), TestGuardFailsInAnOpenCluster; `security` TestSandboxEscape, TestSandboxModelProxy | gVisor with plain Docker: a Linux host with `runsc` |
| 5 | Opens PR or MR | proven | `connect` TestRefusedOnGitHub, TestGiteaStateAndMerge, TestPairs; skeleton tests | Live GitHub: `PROOFMILL_GITHUB_TOKEN`, `PROOFMILL_GITHUB_REPO` |
| 6 | Tests and fixes | proven | `judge` TestTests, TestVanishedTests, TestCoreCI, TestBreakerGo, TestBreakerNode, TestBreakerPython | |
| 7 | Review agent | UNPROVEN | `judge` TestReview and TestReviewScore prove the measurement with stub models | 8 of 10 defects with a real model: a model key, then `proofmill review-score e2e/judge/testdata/review` |
| 8 | Deeper checks | proven | `judge` TestDeeper, TestPacks, TestBreakerAttacks, TestBreakerScannerBlind | A plan with a cloud provider needs a cloud account |
| 9 | After merge | proven | `learn` TestBrokenReleaseLeadsToARevert, TestMainPipeline, TestInfrastructureNeedsANewPlan, TestUndoRevertsAllReposInReverseOrder | Argo CD on the joined code: running. Reverts on GitHub and GitLab: tested on Gitea only |
| 10 | Memory | proven | `learn` TestMemoryKeepsTheUsefulLessonAndRemovesTheHarmfulOne with a scripted worker | With a real model: a model key |
| 11 | Gates and roles | proven | `govern` TestPanel, TestAutonomyOnGitea, TestUnsafe; `factory/web` TestLogin, TestRolesAndForms, TestApprovals | A real login provider; the panel by keyboard was checked by hand only |
| 12 | Audit and cost | proven | `govern` TestRunOverItsLimitIsStopped, TestOpenTelemetryCollector; `run` TestALimitStopsAHarnessBetweenTwoCalls; `factory/audit` TestHiddenChanges, TestTampering | |
| 13 | Model choice | proven | `run` TestJobWithHarness with OpenCode and Codex on a stub model, TestPlannerWriterAndReviewerInOneJob, TestModelChoiceOff | Real calls to any provider: a model key. Claude Code: its terms accepted by a person |
| 14 | Self-host | proven | `run` TestComposeWithoutInternet, TestChart (kind) | |
| 15 | Own GitLab | working | `connect` TestGitLab against GitLab CE 19.6.4 | Rerun on the joined code: running. GitHub Enterprise Server: `PROOFMILL_GHES_*` |
| 16 | Jira Data Center | proven | `factory/intake` TestJiraDataCenterContract, TestJiraDataCenterControls against the public API docs | A real server: `PROOFMILL_JIRA_DC_*` |
| 17 | Extend | proven | `learn` TestEveryPortCanBeExternal, TestAnExternalPortCanStopTheJob, TestMCPGivesNoMoreThanTheRole, TestAnotherFactoryAsTheEngine; a fresh agent built a provider in a container (`docs/factory/learn/fresh-agent`) | A real Optio as engine |

`internal/server` TestEvents_ChangeSignalDuringCatchUp of Sortie fails about one time in fifteen, on `main` as well.
