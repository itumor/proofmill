# Status

| Phase | State |
|---|---|
| 0. Prove the base | **done**: Sortie is the base (D1 in `DECISIONS.md`) |
| 1. Walking skeleton | **done**: `make demo` runs the path through Sortie's orchestrator |
| 2. Five workstreams | **done**: Connect, Run, Judge, Govern and Learn are joined |
| 3. Join and attack | **done**: whole jobs between trackers and forges are proven; four attackers found 33 holes. 31 are closed, two are written limits (`docs/factory/security`) |
| 4. Prove autonomy | **UNPROVEN**: the exam is ready and tried with a stub model (`RESULTS.md`). It needs `PROOFMILL_ANTHROPIC_KEY` |
| 5. Usable by strangers | done on this machine: a fresh agent finished the quickstart in a clean container with only the README, in ten minutes. The source is published at `github.com/itumor/proofmill`; there is no release and no image yet, see `docs/factory/guides/publish.md` |
| 6. Proof round | **done**: each feature tried again as a user by five sessions, about 80 mistakes fixed, everything run again on the joined code: `docs/factory/proof/REPORT.md` |

Next step: a model key for the exam, then one real issue of this repo at level `propose`. Then the decision about a first release.

Commands: `make factory-test` (ours, needs Docker), `make test` (Sortie and ours; run it in a Linux container, because some of Sortie's own tests fail on macOS), `make demo`, `make demo-clean`, `python3 contracts/check.py`.

States: `todo`, `working`, `proven`, `failed`, `UNPROVEN`. `proven` means: a separate Breaker attacked it, the proof has a control that must fail, and the lead ran it again on the joined code. "Live" means a real service on the internet. Test names are below `e2e/` unless a package is named.

The 17 rows are the goals of the first version, not everything that Proofmill can do. The page Setup of the panel lists every feature and whether it is on: [Web panel](docs/factory/govern/README.md#web-panel).

| # | Feature | State | Proof | Not proven, and what it needs |
|---|---|---|---|---|
| 1 | Queue intake | proven | `connect` TestSameEventThreeTimes, TestWebhookAndSchedule, TestIntakeSettings, TestATrackerThatRefusesIsAskedPolitely | Live services: variables in `docs/factory/connect/README.md`, then `connect` TestLive |
| 2 | Plan step | proven | `judge` TestPlan, TestBreakerPlanChecks, TestCoreClass; `run` TestPlannerWriterAndReviewerInOneJob with a stub model | A real model as planner: a model key |
| 3 | Parallel agents | proven | `run` TestCrashWithSixJobs, TestCrashWhilePublishing, TestOneWriterPerArea, TestCrashAndOtherPeople, TestCIAfterCrash, TestCrashAttack (two rounds of a fresh attacker) | |
| 4 | Sandbox | proven | `run` TestSandboxDocker, TestSandboxKubernetes (kind, also with gVisor), TestGuardFailsInAnOpenCluster; `security` TestSandboxEscape, TestSandboxModelProxy | gVisor with plain Docker: a Linux host with `runsc` |
| 5 | Opens PR or MR | proven | `connect` TestRefusedOnGitHub, TestGiteaStateAndMerge, TestPairs; skeleton tests | Live GitHub: `PROOFMILL_GITHUB_TOKEN`, `PROOFMILL_GITHUB_REPO` |
| 6 | Tests and fixes | proven | `judge` TestTests, TestVanishedTests, TestCoreCI, TestBreakerGo, TestBreakerNode, TestBreakerPython | |
| 7 | Review agent | proven | 10 of 10 planted defects and no false alarm with `claude-sonnet-5-6` on 2026-12-31 (`RESULTS.md`); `judge` TestReview and TestReviewScore prove the measurement with stub models | The way with an API key: a model key, then `make review-score`. `gpt-6.2-sol` missed the target with 5 false alarms |
| 8 | Deeper checks | proven | `judge` TestDeeper, TestPacks, TestBreakerAttacks, TestBreakerScannerBlind | A plan with a cloud provider needs a cloud account |
| 9 | After merge | proven | `learn` TestBrokenReleaseLeadsToARevert, TestMainPipeline, TestInfrastructureNeedsANewPlan, TestUndoRevertsAllReposInReverseOrder, TestArgoCDReleases (kind) | Reverts on live GitHub |
| 10 | Memory | proven | `learn` TestMemoryKeepsTheUsefulLessonAndRemovesTheHarmfulOne with a scripted worker | With a real model: a model key |
| 11 | Gates and roles | proven | `govern` TestPanel, TestAutonomyOnGitea, TestUnsafe; `factory/web` TestLogin, TestRolesAndForms, TestApprovals, TestLine, TestLive, TestSetupShowsNoSecret | Entra, Okta or Google as the login: Dex is proven (`govern` TestNumberedTicketWithRealLogin) |
| 12 | Audit and cost | proven | `govern` TestRunOverItsLimitIsStopped, TestOpenTelemetryCollector; `run` TestALimitStopsAHarnessBetweenTwoCalls; `factory/audit` TestHiddenChanges, TestTampering | |
| 13 | Model choice | proven | `run` TestJobWithHarness with OpenCode and Codex on a stub model, TestPlannerWriterAndReviewerInOneJob, TestModelChoiceOff | Real models of Anthropic and OpenAI worked together in one job, but not with an API key (`RESULTS.md`). Codex as the writer and a failover between companies: a key of OpenAI. Claude Code: its terms accepted by a person |
| 14 | Self-host | proven | `run` TestComposeWithoutInternet, TestChart (kind) | |
| 15 | Own GitLab | proven | `connect` TestGitLab against GitLab CE 19.6.4 | GitHub Enterprise Server: `PROOFMILL_GHES_*` |
| 16 | Jira Data Center | proven | `factory/intake` TestJiraDataCenterContract, TestJiraDataCenterControls against the public API docs | A real server: `PROOFMILL_JIRA_DC_*` |
| 17 | Extend | proven | `learn` TestEveryPortCanBeExternal, TestAnExternalPortCanStopTheJob, TestMCPGivesNoMoreThanTheRole, TestAnotherFactoryAsTheEngine; a fresh agent built a provider in a container (`docs/factory/learn/fresh-agent`) | A real Optio as engine |

`internal/server` TestEvents_ChangeSignalDuringCatchUp of Sortie fails about one time in fifteen, on `main` as well.
