# Proof: gates and roles, audit and cost, autonomy, web panel

Branch `claude/proof-people-3f2ac4`. Everything ran with the real binary against a real Gitea 1.24
(tickets with numbers), a real Dex 2.44 (login), Docker workers and a planner without a model. The
panel was used in a browser and with curl. "Lab" means that setup.

## What was proven

| Claim | What was done | What was seen | Control | Result |
|---|---|---|---|---|
| A protected plan waits, and exactly this plan is built | Ticket 1, three runs, approval in the panel, one more run | one question, no new planning, request with "Plan 4", which was approved | a class outside `plan_approval` is built at once | proven by hand |
| A rejection is final | rejected, run again | "refused", no request, no new planning | an edited ticket is planned and asked anew | proven |
| A changed ticket or config needs a new answer | edited both | the old question stayed open and could be approved without effect | | fixed (1) |
| The requester cannot approve, also not as admin | Rita opens and approves | 403, no answer in the log | Anna can | proven |
| A requester who is not in the file blocks the approval | ticket by a stranger | 403 with that reason, the page says so before | | proven |
| A policy that changes | no higher version, removed file, removed approver, approver back | refused for all; the job waits for somebody else | a higher version works at once | fixed (2, 3) |
| Roles on every button | viewer, operator, approver, admin, requester on each POST | only the table of the README | the allowed role each time | proven |
| An own gate program can only be stricter | program that forbids the start | every job "refused: the change freeze is on" | program without a version breaks the contract, refused too | proven |
| Login with Dex | five people, wrong password, somebody without a role, removed person, removed while logged in | 401 at Dex, 403, 403, 403 at the next click | the others go on | proven by hand |
| Logout | logout, Back, copied cookie | login page, 303, 401 | the copy worked before | proven by hand |
| Public client, `claim: sub` | policy with both | only the `sub` in the file gets in | mail address refused | fixed (9) |
| Session ends after 8 hours | clock of the session moved in a test | 303 and 401 | one minute left still works | proven in a test, not by waiting |
| `--listen`, `--url` | host, scheme, port, path and capitals in turn | open without TLS refused; capital letters and `:443` locked everybody out | plain host works | fixed (6) |
| Pages in the browser | all seven, desktop width in light, 390 px in dark; approvals by keyboard only | approve and reject with Tab, Enter and Space; focus visible; no page wider than the screen | | fixed (4, 5, 7, 8, 13) |
| An open page follows the jobs | runs while the page is open, panel stopped, panel restarted | news within 5 s; "The factory does not answer. This page may be old."; "You are logged out. Log in again" | | proven |
| Hostile ticket text | script, image, `javascript:` link, template marks, direction signs, 5,000 letters without a space | all shown as text, no console message, nothing too wide | | proven |
| Large log | 5,000 and 20,000 valid records | about 35 and 145 ms a page, machine under load | 416 records | proven |
| Numbers on the pages | Cost and Autonomy against `jq` on the log | equal (51 calls, 12.75 US dollars; 20 of 20) | | proven |
| `usd_per_run` | 1.50 at a limit of 1.00; exactly 1.00 | stopped with that sentence, tried three times at most; exactly at the limit is built | 0.40 is built | proven |
| `usd_per_day` | 3.40 at a limit of 2.00, four tickets more | no further model call | limit raised: built | proven |
| A call without a price stops the job | planner without a price | "a model call has no price, so the limits cannot be checked" | | proven |
| Impossible prices | -3, NaN, Infinity | the plan is refused, nothing booked | | proven |
| Audit log | name changed, record removed, swapped, doubled, end cut, emptied, deleted, one space added, all written again with right hashes | each found by `audit verify` with a stored checkpoint | unchanged log is "valid" | proven |
| A crash in the middle of a record | half a line, then a run | the half line is dropped, the chain stays valid | | proven |
| `audit-export` | parts, whole, beyond the end, changed log | whole export has the same bytes; a changed log ends with an error | | proven |
| OpenTelemetry | 52 real runs to a real collector, collector down, sent twice | 52 spans, 7 of them errors, no ticket text; nothing marked as sent while down; 0 the second time | log: 52 ended runs, 7 failed or refused | proven |
| Levels | observe, propose, shadow, auto, a wrong word | plan only; person merges; "would merge", still open; see below; refused | | proven |
| Unlock | 20 requests, CI by status, 20 merges by a person, practised revert | 19: locked; 20 without the exercise: locked; both: the next one merged alone | | proven twice (also by the attacker) |
| Never merges alone | no CI, CI failed, CI pending, one of two failed, branch changed by a person, network class, `iam/`, Dockerfile, YAML, class without trust | all stayed open or were refused | the pending one merged after CI was green | proven |
| A real revert locks again | `reverted JOB`, then a green request | "would merge", stayed open | | proven |
| `undo --practised` | on an open and a merged request | refused; a draft of the revert | | fixed (11) |
| `--unsafe` | sandbox, gates, audit off, with and without the flag | refused without; warning on all seven pages, in the output and in the request | no warning in a safe run | fixed (10) |

## Mistakes, all fixed

| | What a user would have seen | Commit | Test |
|---|---|---|---|
| 1 | After an edit two questions for one job. Approving the old one said "The next run goes on with it", and nothing happened | `8130f9b5` | `TestANewPlanReplacesTheOldQuestion` |
| 2 | An approver was removed after the approval: the job was refused for good, also when they came back | `8130f9b5` | `TestAnApprovalThatNoLongerCountsAsksAgain`, `TestAskedAgain` |
| 3 | `doctor` said "no problems found" for a policy file that every run and page refused | `952ca4d5` | `TestDoctorSeesThePolicyThatARunRefuses` |
| 4 | Approvals promised that protected classes wait. Only those in `plan_approval` do | `8130f9b5` | `TestApprovalsPageNamesWhatWaits` |
| 5 | Phone: the cost chart began 30 days ago, half of the menu was out of sight. Cost: "rest," as a model, and no word about the time the tables count | `8130f9b5` | `TestPhoneStyles`, `TestCostNamesWhatItCounts` |
| 6 | `--url https://Factory.Example.com` or with `:443`: "unknown host" for everybody. A path was accepted and ignored | `3d794cfe` | `TestURLAsABrowserSendsIt`, `TestPanelRefusesExtraArguments` |
| 7 | Logout and refusals were bare text without a way on. A removed person could not change the account | `b379ed73` | `TestNoPageIsADeadEnd` |
| 8 | Autonomy counted "0 of 20" for a change without a class, which never merges alone, and said "not decided yet" for ever. A reverted job still offered "Report as reverted" | `8972683a` | `TestUnclassifiedNeverMergesAlone`, `TestARevertedJobIsNotReportedTwice` |
| 9 | After a change of `claim` old logins went on under the old name | `d2178bd9` | `TestAnotherClaimEndsTheSession` |
| 10 | `doctor`: "Route 1 has no sandbox: <nil>" | `63b7c1c2` | `TestDoctorNamesASwitchedOffSandbox` |
| 11 | After `undo` or a look at a merged job the panel showed that job as running | `f553b213` | `TestTheRightToRevertIsNoStartOfTheJob` |
| 12 | `run --config other.yaml` ran the config of this folder, `doctor --offline` went online, a pasted checkpoint was refused, `autonomy --dry-run` merged | `952ca4d5`, `4e546bde` | `TestFlagsBehindACommandCount`, `TestAuditFlagsMayStandBehindTheCommand`, `TestAutonomyRefusesWhatItDoesNotKnow` |
| 13 | A long ticket ended with "read the rest in the ticket", without an address | `ea41deb5` | `TestApprovalsLeadToTheTicket` |
| 14 | `reverted --practised` on an open request: "no such request was opened" | `8e65c8c4` | `TestPractisedRevertNamesWhatIsMissing` |
| 15 | `reverted` and `autonomy` worked with `--role viewer` | `e72e319a` | `TestCommandsAskForTheRole` |
| 16 | Two people answered one plan in the same moment: both were told that it counts, and the log held an approval and a rejection | `0498c5f1` | `TestTwoAnswersAtOnce` |

Also corrected: `docs/factory/govern/README.md` and `config.md` (what waits, what ends a login, how
costs are counted, how to check the log, that nothing runs without a sandbox), `2af0c9aa`.
Brothers: the flag mistake (12) was also in `mcp`, `audit-mirror` and `audit-otlp`, fixed there too.

## Second round: two fresh agents with the docs and the binary only

| Attack | Result |
|---|---|
| Gates, login, panel: 46 attempts (roles, forged cookies and origins, odd paths, old hashes, spelling of classes, broken policy files, kill of run and panel) | one mistake (16), run again on the new binary: one answer of eight counted, seven got 409 |
| Audit, cost, autonomy, commands: about 35 attempts | one mistake (12). Every change of the log was found |
| "A ticket without its label is still built" | not confirmed. The tracker shows that the label was never taken away. Without it an approved ticket stays out; with it again it was built |
| "The day limit can be passed by parallel jobs" | true only for a planner that names its cost at the end, once for each job. The guide says so now |

## Not proven, and known limits

| What | Why, and what it needs |
|---|---|
| `TestNumberedTicketWithRealLogin` in `e2e/govern` (Dex and a ticket with a number) | `UNPROVEN`: in its first run every login ended with 500, also the control. The panel logged no error; the test gave Dex a password hash of cost 4, which Dex probably refuses. Corrected, not run again yet. The other five tests of the folder passed, and the same path was walked by hand, see above |
| Expiry after 8 real hours | tested with a moved clock only. Needs a browser that stays open for 8 hours |
| A login provider other than Dex (Entra, Okta, Google) | `UNPROVEN`: needs an account and a client there |
| Panel behind a real TLS proxy | `UNPROVEN`: `--url https://...` was checked with the Host and Origin headers that a proxy sends |
| A real model behind a planner that lowers a class | the planner names the class, and the text of the ticket is its input. If the requester rewrites a `network_exposure` ticket as `code`, the new plan is `code` and needs nobody. Only paths that the factory knows (`iam/`, CI files, migrations) are caught. Whoever needs more sets `plan_approval: [all]` |
| Sums of a run that was killed | they are in the log and on the Cost page, but that run sends no trace |
| At `propose` the panel does not follow the merge | the job stays "for a person". Only `shadow` and `auto` watch the request |
| A run that was stopped from outside | shows as moving until the next run |
| The question of a closed ticket | stays on Approvals. An answer has no effect until the ticket is open again |
| A refused policy file | every page answers with an error (500) and the reason. It is closed, but not pretty |

## How to see it again

```bash
go vet ./factory/... ./e2e/govern
go test ./factory/web ./factory/gates/... ./factory/cli ./factory/afterwards ./factory/audit ./factory/memory
(cd e2e/govern && ../../scripts/slot.sh docker go test -count=1 -timeout 15m .)   # Gitea and Dex in containers
```
