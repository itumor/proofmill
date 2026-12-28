# Status

| Phase | State |
|---|---|
| 0. Prove the base | **open**: Sortie has not been built or run (D1 in `DECISIONS.md`) |
| 1. Walking skeleton | **done**: `make demo` from a clean clone leaves a request with evidence |
| 2 to 5 | not started. Phase 2 waits for the base, because all five workstreams build on it |

Next step: build Sortie at the pinned commit in a container, run one mock job, then the sandbox trial.

Commands: `make test` (everything, needs Docker), `make demo`, `make demo-clean`, `python3 contracts/check.py`.

States: `todo`, `working`, `proven`, `failed`, `UNPROVEN`. No feature is `proven` yet: the tests so far were written by the builder, and the rules ask for a separate Breaker.

| # | Feature | State | Evidence so far |
|---|---|---|---|
| 1 | Queue intake | working | File tickets only. The same ticket run three times gives one request: `go test ./e2e` |
| 2 | Plan step | working | A plan without checks is refused: `go test ./e2e`. No model writes plans yet |
| 3 | Parallel agents | todo | none yet |
| 4 | Sandbox | working | No network, no variables, no root, no socket, with a control: `go test ./e2e`. The allow list is missing |
| 5 | Opens PR or MR | working | Fake secret and file outside the plan refused on Gitea, off switch works: `go test ./e2e`. GitHub, GitLab and Breaker tests are missing |
| 6 | Tests and fixes | working | Acceptance checks run in a second sandbox: `go test ./e2e`. No repair rounds yet |
| 7 | Review agent | todo | none yet |
| 8 | Deeper checks | todo | none yet |
| 9 | After merge | todo | none yet |
| 10 | Memory | todo | none yet |
| 11 | Gates and roles | working | Role table and requester rule: `go test ./internal/gates`. No login yet |
| 12 | Audit and cost | working | Changed, removed, cut off and rewritten logs detected: `go test ./internal/audit`. No cost limits yet |
| 13 | Model choice | todo | none yet |
| 14 | Self-host | todo | none yet |
| 15 | Own GitLab | todo | none yet |
| 16 | Jira Data Center | todo | none yet |
| 17 | Extend | working | External program protocol: `go test ./internal/provider`. No feature uses it yet |
