# Proof: tickets and requests

Features 1 (intake), 5 (requests), 15 (own GitLab) and 16 (Jira Data Center), checked on 2026-12-29.
Real servers: Gitea 1.24 and GitLab CE 19.6.4 in containers. GitHub, Jira and Linear have no free
server, so their part ran against fakes that were first made as strict as the public API documents.

## What was checked

"Life cycle" is one ticket over many runs: refused and run again; waiting; approved, then built from
exactly the approved plan with no second planning; text changed in between; closed and reopened;
request closed or merged by a person; the data folder lost.

| Claim | What was done | What was seen | Control | Result |
|---|---|---|---|---|
| A ticket is planned once, waits, and is built from the approved plan | life cycle on Gitea, repos `shop` and `Web_Shop.2` | one plan, one request with exactly this plan, a new plan only after an edit | the same test fails with the router, ledger and gates from before this round: two plans, no request | proven |
| The same on an own GitLab, with a Developer account | life cycle on GitLab CE, nested groups, private certificate | not run to its end: one try stopped at a wrong address in the test itself (`4d0212e5`), and the corrected test found no 6 GB of free disk | as above | UNPROVEN |
| The same number in two projects, and on two routes, is two tickets | three routes, two projects, one code repo on Gitea | three plans, two approved, two requests; the ticket nobody approved kept its label | each request holds the change of its own ticket | proven |
| Every tracker works with every forge | Jira Data Center, Jira Cloud, Linear, GitHub, Gitea to GitHub and Gitea: doctor, plan, wait, approve, build, run again | 10 of 10 pairs: one plan, one request with this plan, the ticket moved to review; only Gitea is real here | the plan built is compared with the plan approved | proven |
| The same pairs with GitLab on one side | the five trackers to GitLab, GitLab to GitHub, Gitea and another GitLab project | 8 of 8 pairs, the same way; GitLab and Gitea are real | as above | proven |
| More than one page of tickets is read | 120 tickets on Gitea and on GitLab | all 120 on both | the number read is compared with the number made | proven |
| A second request is never opened, also when the data is lost | life cycle, the data folder removed between runs | still one request for each ticket after it was closed, merged or put back, and no new plan | the requests on the server are counted | proven |
| Limits of a server do not end a job | 429, 403 with a rate limit, 502 to 504 and `Retry-After` on GitHub, GitLab, Gitea and all trackers | the call waits, at most a minute, and goes on | a 403 for a missing right is not repeated and says its reason | fixed |
| The names of branches, jobs and tickets fit together | a ticket is looked up by the name of its job, on every kind of tracker | the ticket is found, with odd project names too | a name of another project finds nothing | fixed |
| Two servers with the same project key need separate repos | two Jira servers, two forges with one project path | the factory refuses to start | the same server with another token is accepted | fixed |
| Webhook: signature, answers 201, 200, 409, 500, own names, size | the example that GitHub publishes for its signature; wrong key, body and header | only the signed body is taken | wrong key, body or no header: 401 | proven |
| The webhook listens on this machine only | started the binary, asked the system for its address | `127.0.0.1:8099` | none needed | proven |
| A schedule makes one ticket for each period and makes up for none | clock moved over Mondays and over weeks without a run | one ticket each Monday at 03:00 UTC | 02:59 gives none | proven |
| The guide names the rights that a Gitea token needs | an account that may only write to the repo, scopes as in the guide | the whole life cycle passed | without `read:user` `doctor` names the missing scope | fixed |
| The config examples of the guides load | cut out of the GitHub, GitLab, Jira and air-gapped guides, `doctor --offline` | all five: no problems found; `packs images` lists the images | a route with a wrong form and a key given twice are refused | proven |
| `ca_file` is relative to `factory.yaml` | started the factory in another folder | the file was not found | an absolute path worked | fixed |
| An author cannot approve their own text | creator and later editors on Jira, GitHub and GitLab | not counted; a full page of changes counts as somebody unknown | another person is counted | fixed |

### The second round

A fresh agent got the documents and the binary only, and tried 29 things on a real Gitea. 18 held: odd
names of repos, no second request after closing, merging, a deleted branch or lost data, `undo`,
`open_requests`, the lock of a data folder, the rules of plan text, a ticket that is repaired and runs
again, status names, labels of an organization, renamed repos, the off switches, webhook, schedules,
`audit verify`, `query`. Nine did not. The last seven rows below are the mistakes; the other results
were wrong sentences in the documents (tabs, folded sections, scopes of a token), now corrected.
The six cases that a run can show were repeated on a real Gitea with the fixed program, and each now does
what the documents say: the plan in a ticket file opens a request, 8 bad tickets get no comment, only the
ticket with both labels moves, `doctor` names folder and file, the flag is refused, the open request is found.

## Mistakes found and fixed

| What a user would have seen | Commit | Test |
|---|---|---|
| Enterprise Server 3.19 and 3.20 list only an older API version than the one the tracker asked for | `b215e7b4` | `TestEnterpriseServerGetsTheFirstVersion` |
| One deleted GitHub issue hid the state of all the others | `b215e7b4` | `TestFetchIssueStatesByIDs_DeletedOmitted` |
| Jira Cloud: line breaks, mentions, emoji and links were missing from the text, so a plan could be read wrongly | `07f28b54` | `TestFlattenADF_InlineNodes` |
| Jira Data Center: one deleted issue made the server refuse the state of the others | `07f28b54` | `TestStatesByID_AskForWhatIsThere` |
| Another label or limit threw away an approved plan; it was planned, paid and asked again | `5c7e164c` | `TestAWaitingTicketKeepsItsPlan` |
| A ticket whose request was already there was planned and paid once more | `5c7e164c` | `TestATicketWithARequestIsNotPlannedAgain` |
| After an edit the panel offered the old plan too, and approving it did nothing | `5c7e164c` | `TestOnlyTheNewestPlanOfATicketIsOpen` |
| A rate limit of GitHub was reported as a missing right, and the job ended | `285a0196` | `TestGitHubRateLimitIsNotAMissingRight`, `TestFetchWaitsForARateLimitWith403` |
| A refusal of GitHub or Linear did not name its reason | `285a0196` | `TestARefusalNamesItsReason`, `TestLinearSaysWhy` |
| A fine-grained GitHub token cannot read checks: the guide asked for one, and `doctor` accepted it | `285a0196` | `TestATokenThatCannotReadChecksIsFoundAtOnce` |
| A request moved to another base branch was not found, so a second one could be opened | `285a0196` | `TestFindSeesARequestForAnotherBase` |
| `lesson propose` asked GitHub, GitLab and Gitea for the name of the job instead of the number | `285a0196` | `TestATicketIsFoundAgainByTheNameOfItsJob` |
| Jira Cloud: a full page of changes hid older editors, who could then approve their own text | `285a0196` | `TestAFullPageOfJiraChangesHidesOlderOnes` |
| Two servers with one project path shared the names of jobs and branches | `285a0196` | `TestSameProjectOnTwoServers` |
| `undo` did not find a repo written with other capitals than the forge uses | `54fbacda` | `TestUndoKnowsTheRepoInAnySpelling` |
| The documents asked for "write access" on Gitea; a token without the scope `read:user` was refused | `7ec5accb` | `TestLifecycleOnGitea` |
| `ca_file` was looked up in the current folder, not beside `factory.yaml` | `866956cd` | `TestTheCertificateLiesBesideTheConfig` |
| A plan in the text of a ticket file was not used: "the ticket has no plan" | `5f9f7520` | `TestPlanInTheTextOfATicketFile` |
| With another name for `todo`, a ticket without the label of the route was worked on too | `5f9f7520` | `TestAnotherTodoKeepsTheLabelsOfTheRoute` |
| Gitea: after the data was lost and another branch became the default, a ticket with an open request failed in every run | `5f9f7520` | `TestGiteaFindsAnOpenRequestWithAnotherBase` |
| Failed tickets got the comment "raise agent.max_sessions", which is not the reason and not a setting of the factory | `cf2adeac` | `TestNoCommentAboutTheOrchestrator` |
| `doctor` found no problems with a missing ticket folder and with ticket files that a run refuses | `cf2adeac` | `TestDoctorNamesTicketsThatNeverRun` |
| `doctor -offline` ignored the flag without a word and called the servers | `cf2adeac` | `TestFlagsAfterTheCommand` |
| A wrong status name was reported at a wrong place of `factory.yaml` | `cf2adeac` | `TestAWrongStatusNameHasNoWrongPlace` |

The fakes of GitHub, Jira and Linear in `e2e/connect/stub` were more lenient than the public API. They
now refuse unknown fields, wrong versions, wrong states and missing rights (`285a0196`,
`stub/github_test.go`, `stub/trackers_test.go`).

## Unproven, and what it needs

- **The life cycle on a real GitLab:** 6 GB of free disk and the `big` slot; the last command below runs it.
  All other parts of `TestGitLab` passed on the real server (pairs, paging, refusals, state and merge), before the
  last seven fixes; the one that reaches GitLab changes
  the labels a ticket needs when `statuses` renames `todo`, and it is tested without a server only.
- **GitHub.com and Enterprise Server:** `PROOFMILL_GITHUB_*`, `PROOFMILL_GHES_*`. That Enterprise Server
  refuses the newer API version is read from its documents, not seen. A token of a GitHub App is untried.
- **Jira Cloud, Jira Data Center, Linear:** `PROOFMILL_JIRA_*`, `PROOFMILL_LINEAR_*`. The queries for Linear
  are pinned, not compared with its public schema.
- **Paid functions:** required approvals of GitLab Premium, merge queues, drafts in private GitHub repos.
- **`ca_file` behind an HTTP proxy**, which the documents say does not work.

## Known limits, not fixed

- Another spelling of `path`, a renamed project or a moved ticket gives the job a new name.
- Other labels or another `query` of a route give it a new folder: waiting plans are made again.
- After this upgrade every waiting ticket is planned once more.
- The tracker gets no comment when a ticket waits or is refused; only the panel and the log say so.
- The plan of a closed ticket stays in the panel until it is answered.
- One ticket on two routes with the same repos is planned by both.
- Jira steps with required fields fail, and the job says so. A deleted issue in a Jira Cloud key search is still a 400.
- Gitea finds a closed or merged request only while the default branch keeps its name.
- `doctor` does not see the scopes of a token. With one that may read tickets but not write them, the request
  opens, `run` ends well, and the ticket keeps its label; only a warning in the log of the run says so.
- A plan in a folded section (`<details>`) counts. An older test wants it so; a reader may miss it.
- Of two routes with the same tracker, the same labels and other repos, only the first one works, without a word.
- Two factories with a data folder each on one repo can open two requests for one ticket at the same moment.
- The place of a wrong name in `factory.yaml` is left out, because the schema library reports a wrong one.

## Show it again

```bash
go test ./factory/... ./internal/scm/github ./internal/tracker/... ./e2e/connect/stub
scripts/slot.sh docker go test -count=1 -timeout 45m ./e2e/connect
PROOFMILL_E2E_GITLAB=1 scripts/slot.sh big go test -count=1 -timeout 50m -run '^TestGitLab$/one_ticket_over_many_runs' ./e2e/connect # without the part after the slash: all of it
```
