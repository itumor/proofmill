# Status

| Phase | State |
|---|---|
| 0. Prove the base | **done**: Sortie is the base (D1 in `DECISIONS.md`) |
| 1. Walking skeleton | **done**: `make demo` runs the path through Sortie's orchestrator |
| 2. Five workstreams | briefs ready in `docs/factory/briefs`, sessions not started: the app needs the user to say so |
| 3 to 5 | not started |

Next step: start the five sessions (one worktree each), then take in their hand-backs (rules in `WORKSTREAMS.md`).

Commands: `make factory-test` (ours, needs Docker), `make test` (Sortie and ours; run it in a container), `make demo`, `make demo-clean`, `python3 contracts/check.py`.

States: `todo`, `working`, `proven`, `failed`, `UNPROVEN`. No feature is `proven` yet: the tests so far were written by the builder, and the rules ask for a separate Breaker.

| # | Feature | State | Evidence so far |
|---|---|---|---|
| 1 | Queue intake | working | File tickets only. The same ticket run three times gives one request: `go test ./e2e` |
| 2 | Plan step | working | A plan without checks is refused: `go test ./e2e`. No model writes plans yet |
| 3 | Parallel agents | todo | none yet |
| 4 | Sandbox | working | No network, no variables, no root, no socket, with a control: `go test ./e2e`. The allow list is missing |
| 5 | Opens PR or MR | working | Fake secret and file outside the plan refused on Gitea, off switch works: `go test ./e2e`. GitHub, GitLab and Breaker tests are missing |
| 6 | Tests and fixes | working | Acceptance checks run in a second sandbox: `go test ./e2e`. A repair round fixes a first bad patch, an impossible job stops at `repair_rounds`. A Breaker test is missing |
| 7 | Review agent | todo | none yet |
| 8 | Deeper checks | todo | none yet |
| 9 | After merge | todo | none yet |
| 10 | Memory | todo | none yet |
| 11 | Gates and roles | working | Role table and requester rule: `go test ./factory/gates`. No login yet |
| 12 | Audit and cost | working | Changed, removed, cut off and rewritten logs detected: `go test ./factory/audit`. No cost limits yet |
| 13 | Model choice | todo | none yet |
| 14 | Self-host | todo | none yet |
| 15 | Own GitLab | todo | none yet |
| 16 | Jira Data Center | todo | none yet |
| 17 | Extend | working | External program protocol: `go test ./factory/provider`. No feature uses it yet |
