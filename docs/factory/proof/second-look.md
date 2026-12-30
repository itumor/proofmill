# A second look at what the factory merged

The factory builds, checks, reviews and merges its own changes. This is an independent review of the
67 requests that were merged from #112 to #209, on 2026-12-30, against `main` at `cf3fbc54`.

**Three mistakes are important.** Finding 1 matters for a project at the level `auto` whose forge has no branch
protection. Finding 2 matters for every project that merges alone, from #208 on, and needs an unusual change to
do harm. Finding 3 lets a secret under some names into a request. Whether one of them already did harm was not looked for.

## How it was done

Reviewers with fresh context read one area each: router; gates and what follows a merge; checks and packs; web;
commands and settings; results, intake and plan; promises of the documents. They read the ticket, the change
and the code as it is now. **A finding counts only with a test that fails**, repeated or read line by line by the
lead of the review. Before a repair, the ticket, the documents and `DECISIONS.md` were asked whether the behaviour is
meant. About twenty claims of the reviewers fell at that point, see [Dropped](#dropped).

## Proven mistakes

Each has a request of its own, with the test that failed before.

| # | Weight | Mistake | Came with | Test | Request |
|---|---|---|---|---|---|
| 1 | **important**: merges what must wait for a person | At the level `auto` the factory merged although a reviewer had asked for changes, or the forge reported a conflict. Only the path of `auto_now` asked. | older than #112, missed when #147 and #164 touched the same function | `TestAutoWaitsWhenSomebodyObjects` | #237 |
| 2 | **important**: merges what must wait for a person | A deletion of any folder counted as the removal of an own temporary folder, when the variable was extended with `+=` or was the parameter of a function inside the function. | #208 | `TestDetect`, new cases | #238, #247, and then the rule was taken out in #231, because it kept having holes |
| 3 | **important**: secrets | The search for secrets missed names such as `api-key`, `access_key` and `secret_key`, and values without quotes such as `NAME=value`. It guards the plan, the change and the reports. | older; #200 relies on it | `TestSecretUnderOtherNames` | #239 |
| 4 | middle: a check that proves nothing | A test run that was killed counted as "fails without the change", so a check that never fails could pass as proof. | #207 | `TestAKilledRunProvesNothing` | #240 |
| 5 | small to middle: wrong content | A line that both sides of a conflict had added stood in the file twice. The comment promised what git does, and git keeps it once. | #201 | `TestKeepBoth…`, four cases | #241 |
| 6 | small to middle: wrong picture | The page **Autonomy** said "no, a person merges" for a project that merges at once. | older; #164 and #168 changed the rule, not the page | `TestThePageSaysWhoMergesAtOnce` | #242 |
| 7 | small: wrong picture | The warning "Nothing in the factory stops the cost" ignored `usd_per_project_day`. | #163 | `TestTheMoneyWarningKnowsTheAmountOfAProject` | #243 |

One more was proven, ticket #244, and is repaired after a decision: a ticket that waits for a free place was dropped until
the round ended when one listing of the tracker came without it, for example because a person took the label off and set
it again (#203, `dispatchInput` in `internal/orchestrator/once.go`). Now it waits on, and when a place is free, two
listings in a row have to come without it. `TestOnce_AWaitingIssueSurvivesAFetchWithoutIt` holds it.

## What the first reviewer missed

- **A second path beside the shared rule.** Finding 1: two ways lead to a merge, and only one asked for objections.
- **A rule that reads text, tested with the expected spelling only.** Findings 2 and 3. The tests had `tmp = data` and not
  `tmp += …`, and `token: "…"` and not `API_KEY=…`.
- **"Did not finish" taken as "failed".** Finding 4. Exit code 137 says nothing about the change.
- **A promise in a comment that no test holds.** Finding 5: "as git does it" was never compared with git.
- **A new limit or level that its neighbours do not know.** Findings 6 and 7: the rule changed and the text that
  describes it stayed.
- **A title that promises more than the change.** #144, #146, #147, #151 and #163 do less than their tickets are called. Their
  documents are honest about it.
- **Windows that are never full in a test.** One page of 100 issues, one listing, one round.

The first five have one thing in common: the reviewer judged the lines that changed, and the mistake is in what
stands beside them.

## Suspicions

Read in the code and not proven. Each line says what would prove it.

**Merging**
- A request that is opened again at the same commit forgets that the factory merged it, and earlier refusals
  (`Replay` in `factory/gates/autonomy/autonomy.go`). A test on the log shows it; no run of the router was found that writes
  such a log.
- A repair ticket is found again by its first line, and its other text is not compared (`Open` in
  `factory/intake/opener.go`; a test shows it). Whoever uses that needs write access to pass the last question before the merge, and
  with write access can change the real ticket as well.
- The branch moves between the last check and the merge without a conflict. The documents promise only that the judged commit
  passed. The look at the target branch afterwards is the defence.
- A crash between "merging" and "merge" leaves the request to the next look, and what the forge says then decides.
- After a failover the evidence of the review does not name the model that answered (#157).
- A schema that names the same setting twice counts as "only new settings" (#208), because later text wins in JSON. In this
  repo `contracts/check.py` refuses such a schema now, so the CI fails. In another repo the way is still open.

**Work and places**
- A job that goes on after a crash with one of two requests open does not ask for `open_requests` again (#156, #148).
- A slow tracker holds the loop that also ends jobs, for up to 30 seconds a page (#203). A stop ends the call.
- `usd_per_day` can be passed by the calls that run at the same moment, and `review-score` is not counted (documented).

**Tickets and what follows a merge**
- The search for an existing repair ticket reads the newest 100 issues. With 100 newer ones a second ticket appears.
- The title of a request of a bot stands in the ticket without a mark that it is foreign text (#127).
- The text of a page that is checked after a release can call the release broken. That is the safe direction.
- When the CI of the target branch filters by path, a green newest commit can hide a check that did not run (#164). The code
  says so.

**Pages**
- With auto mode on, the page Automation shows the single switches as they are stored, which reads as "a person merges".
- An approved plan is "Start a run" on the first page and "moving" in the queue.
- Drafting a revert may hold the page for five minutes, longer than most proxies wait.
- No page shows the readings of the breaker (#158) or what a project spent of `usd_per_project_day` (#163).

## Dropped

Claims that looked like mistakes and are not:

- `auto_mode` lies over the level of each class. `DECISIONS.md` and the documents say so.
- A file that extends a company file can give its **own** model the price 0. `docs/factory/security/people.md` allows prices for what the
  base does not use.
- A change counts as healthy through a newer commit although its own run still works (#204), one merged request of a ticket
  is enough for `after:KEY` (#137), a repeat that differs only in blanks ends a job (#154), a restart uses no try (#156), and the
  fixtures of a scenario can be edited by the writer (#198). All are written down.
- "Three guards of the merge have no test": the reviewer had left out the tests that hold them,
  `TestWhatStopsAMergeAtOnce` and `TestAFailureTurnsItOff`.
- "A stop waits for a silent tracker": the fake in that test ignored the end of the context, and the real clients obey it.
- Who set the label of a ticket is not asked again before a merge. That is no way in: the merge uses the text that people
  with write access vouched for, its hash is compared, and a new look at the ticket records the new label and holds.
- A GitLab pipeline without a single job does not exist: GitLab makes none when its rules skip every job. The factory reads
  that as "no CI" and waits, and it waits for a pipeline of skipped jobs too (`TestGitLabCI`).

## Combined requests

#142, #148 and #159 joined 22 other requests. Every line that one of them had added was looked for in the result:
of 7,777 lines, 44 were missing, and all of them are there in a changed form (a merged condition or another
indent). No line of a document or of code stands twice because of a join.

## Not covered

- #117, #120, #122, #126, #132, #133 and #138 were read in parts: the functions that decide, not each line. #143 (8,900 lines) and
  #159 were read through the requests that they join. #209 is a design brief with pictures and was not judged.
- Requests that were merged while this review was written, such as #214, #215 and #218.
- No real forge, model or cluster was used, and no Docker or `e2e` suite was run by hand. GitHub runs them for each request.
- The pages were tested through their HTML and not looked at in a browser.
- The code of Sortie below the factory was read only where one of these requests changed it.

## Show it again

```bash
go test -count=1 -run 'AutoWaits|Detect' ./factory/gates/autonomy
go test -count=1 -run 'SecretUnder' ./factory/patch
go test -count=1 -run 'KilledRun' ./factory/checks
go test -count=1 -run 'KeepBoth' ./factory/router
go test -count=1 -run 'MoneyWarning|WhoMergesAtOnce' ./factory/web
```
