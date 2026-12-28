# Hand-back: Connect

Branch `claude/ws-connect-b00157`, with local `main` (983c840f) merged in. The commit is the one that holds this file.
User guide: [README.md](README.md).

## 1. Features

Commands run from the root of the repo. They need Go, git and Docker. No test needs a login.

| Item | State | Command | Result |
|---|---|---|---|
| 1 Intake: the same event three times is one job, for Jira Data Center, Jira Cloud, Linear, GitHub issues (stubs) and Gitea issues (real Gitea), by polling only | proven | `go test -count=1 -v -run TestSameEventThreeTimes ./e2e/connect` | PASS, 5 of 5 |
| 1 Intake: GitLab issues | proven on GitLab CE | `PROOFMILL_E2E_GITLAB=1 go test -count=1 -v -timeout 45m -run TestGitLab ./e2e/connect` | PASS, 4 of 4, on a fresh container |
| 1 Webhook and schedule: three deliveries are one request, a wrong signature is refused | proven | `go test -count=1 -v -run TestWebhookAndSchedule ./e2e/connect` | PASS |
| 1 Off switch and status names | proven | `go test -count=1 -v -run TestIntakeSettings ./e2e/connect` | PASS |
| 1 Labels on Gitea: a label of the organization lets no other ticket in | proven | `go test -count=1 -v -run TestGiteaLabels ./e2e/connect` | PASS |
| 5 A fake secret, a file outside the plan and a patch that is too large are refused, judged by what is on the forge; off switch | proven on a GitHub stub with real git, and on GitLab CE | `go test -count=1 -v -run TestRefusedOnGitHub ./e2e/connect` | PASS, 5 of 5 |
| 5 `State`, `Merge`, drafts and `CommitCI` on Gitea: another head, a draft, a reader's approval and an approval of a former member are refused | proven on real Gitea | `go test -count=1 -v -run TestGiteaStateAndMerge ./e2e/connect` | PASS |
| 5 The same rules for all three forges, case by case | proven on stubs | `go test -count=1 ./factory/forge ./factory/intake` | PASS |
| 15 GitLab CE 19.6.4: private CA, own port, groups in groups, whole jobs, approvals, CI, drafts, merge order, a fork with our branch name | proven | the GitLab command above | PASS, 4 of 4, on a fresh container |
| 15 GitHub Enterprise Server | stub only (`/api/v3`), live `UNPROVEN` | `TestRefusedOnGitHub` | needs a server |
| 16 Jira Data Center: REST v2, token, paging, status names, rate limit | proven against the public docs, which `factory/intake/jira_test.go` cites; live `UNPROVEN` | `go test -count=1 -v -run TestJiraDataCenter ./factory/intake` | PASS |
| One ticket, several repos: linked requests, declared order, one job, no merge out of order | proven on a stub and on GitLab CE | `go test -count=1 -v -run TestSeveralRepos ./e2e/connect` | PASS |

`make factory-test`: exit 0, all packages ok (GitLab skipped). `python3 contracts/check.py`: ok, 13 ports, 8 controls rejected.

The GitLab test skips with a message unless `PROOFMILL_E2E_GITLAB=1` is set. It starts `gitlab/gitlab-ce:19.6.4-ce.0` (pinned by digest, 4 GB) and removes it. It takes about 3 minutes on a quiet machine, and more than 15 when other sessions use all cores.

**Breakers.** The first round found 15 defects in the forge layer and 14 in the intake, the second one 12 more. Those in my folders are fixed and have a test, except the first two under "Open points"; the others are in section 5. No third tester judged the fixes of the second round. Mutants before that round: 5 of 47 survived in `factory/forge` (two for the private CA, which only the GitLab test covers, and three that weaken no refusal), 0 of 36 in `factory/intake`.

## 2. New dependencies and reused code

None in `go.mod`. Nothing was copied from outside. Polling, paging and status changes use Sortie's own adapters, unchanged. Test images: GitLab CE 19.6.4, Gitea 1.24-rootless, alpine 3.25.

## 3. Unproven, and what is missing

No `PROOFMILL_` variable was set. A live run needs:

| What | Variable (proposed name) |
|---|---|
| GitHub.com, issues and requests | `PROOFMILL_GITHUB_TOKEN` and a test repo |
| GitHub Enterprise Server | `PROOFMILL_GHES_URL`, `PROOFMILL_GHES_TOKEN` |
| Jira Cloud | `PROOFMILL_JIRA_CLOUD_URL`, `PROOFMILL_JIRA_CLOUD_TOKEN` |
| Jira Data Center | `PROOFMILL_JIRA_DC_URL`, `PROOFMILL_JIRA_DC_TOKEN` |
| Linear | `PROOFMILL_LINEAR_TOKEN` |

GitLab pipelines of a merged result (a paid feature) are tested on a stub only.

## 4. Defaults I chose

- On GitHub, GitLab and Gitea a status is a label. The first label of the route means "to do".
- A plan in a ticket is a block that starts with `proofmill-plan:`. What cannot be read for sure is refused.
- The author is the creator of a ticket, not the Jira reporter, because a reporter can be edited.
- Bots send signed JSON to `proofmill webhook`; keys get `webhook_` in front. Webhooks of the trackers are not needed, because polling is enough.
- `connections.<name>.path` is the project, team or repo with the tickets.
- An approval on GitLab counts only when it is newer than the push it approves. After a target branch moves it still counts.
- `CommitCI` answers `none` for canceled and skipped runs, so that nobody reverts a commit because of them.

## 5. Changes needed in folders of others

1. **Lead, `factory/config/config.go`:** `Connection` has no field for `statuses`, although `factory.schema.json` allows it, so it is ignored without a word. Add `Statuses map[string]string` with the JSON name `statuses`. Until then the names stand in `features.intake.statuses.<connection>`.
2. **Lead, `factory/router/router.go` (title):** the title of a ticket goes unchanged into the commit message and the request. On a real Gitea, `closes #1` in a title closed another issue after the merge. `[skip ci]` in a title would switch off CI, as the forges document (not tested). Put a zero-width space after `#`, `!` and `@`, and break `[skip ci]` and `[ci skip]`.
3. **Lead, `router.go` (`Bad`, `planned`, `checked`):** with `request` off or autonomy `observe`, a ticket moves to "In Review" although no request exists.
4. **Lead, `factory/cli/cli.go`:** a tracker that cannot be reached stops every later route. Go on with the next route and return the error at the end.
5. **Run, `max_sessions: 1` (D8):** a ticket that failed once, for example because of a typo in its plan, is never tried again after it was corrected. The same holds for a crash between push and opening the request.
6. **Lead, `router.go` and `ports.Run`:** the worker is not told in which repo of a plan it works, and the acceptance checks of a plan run in each of its repos.
7. **Govern:** after the author wrote a ticket, somebody else can edit its plan. Only the author is known, not the last editor.
8. **Lead, `doctor`:** it does not check the connection of the tracker.
9. **Sortie, `internal/httpkit`:** it has no setting for a private CA, so the `ca_file` of a tracker is trusted by the whole process.
10. **Brief:** it names `contracts/forge.json`; the file is `contracts/request.json`.

## 6. Open points

- People who can write to a ticket folder choose keys freely, so such a key can equal the one of a Jira ticket for the same repo. The guide says so.
- An event without a key gets one from its exact bytes. A sender that repeats it with the fields in another order makes a second ticket, so senders should set `key`.
- The merge order stands in the text of the request. Somebody who may edit the text can remove it.
- GitLab CE needs more than 4 Puma threads when four jobs open requests at the same moment. The test sets 16; a real server has its own setting.
