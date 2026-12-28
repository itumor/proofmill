# People: 11 gates and roles, 12 audit and cost, autonomy, web panel

Files: `factory/gates`, `factory/audit`, `factory/web`, `e2e/govern`, `docs/factory/govern`.

- The whole path with a running factory: a numbered Gitea ticket of a protected class waits, a person approves it in the panel, the next run builds exactly that plan, a person merges, the panel shows it. The same with a rejection, with a requester who tries to approve their own ticket, and with a policy that changes in between.
- A real OpenID Connect provider in a container of your own (Dex or Keycloak, throwaway accounts and test passwords made for it): login, wrong person, removed person, expired session, logout.
- Every page, link, button, filter and refusal of the panel in the built-in browser (`mcp__Claude_Browser__*`, not the user's Chrome), with data from real runs: Jobs, a job, Approvals, Autonomy, Cost, Log, Setup. Every role; by keyboard only; 390 pixels wide; light and dark; an open page while jobs move; the factory stopped while a page is open; hostile ticket text; a log with several thousand records, is it still fast? Compare each number on a page with the log.
- Cost: limits for each run and each day stop a running job; the sums are right; a call without a price.
- Audit: change, cut and reorder the log; `audit checkpoint` and `verify`; export; OpenTelemetry.
- Autonomy on Gitea: each level, 20 right decisions, unlock, merge, revert, lock again, and every case where the factory must not merge.
- Every setting, command and claim of `docs/factory/govern/README.md`.

A copy of `make ui-demo` may run on port 8470. Leave it alone and use other ports.
