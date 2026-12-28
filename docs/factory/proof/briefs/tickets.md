# Tickets: 1 intake, 5 requests, 15 own GitLab, 16 Jira Data Center

Files: `factory/intake`, `factory/forge`, `e2e/connect`, `docs/factory/connect`, `docs/factory/guides/{github,gitlab,jira}.md`.

- One ticket over several runs on real Gitea and real GitLab CE: refused and run again; waiting for approval, approved, then run again with exactly the approved plan and no second planning; text changed in between; closed and reopened; request closed or merged by a person; the same number in two projects and on two routes.
- Every pair of tracker and forge in `e2e/connect/pairs_test.go`, with the names that real servers give.
- GitHub and Jira have no free server. Compare our fake servers with the public API docs field by field. Where a fake is more lenient than the documentation, make it strict.
- Webhook, schedule, labels, statuses, more than one page of tickets, rate limits, missing rights, unusual project names.
- Every setting, command and claim of the docs above.
