# Attacks across crashes and outages

## What can break, and how a job ends

`proofmill faults` prints this list, and `proofmill faults NAME` one line of it. The command runs nothing and needs no
settings. The table is `Faults` in `factory/router/faults.go`; the tests read it too, and one of them compares it with
the list here.

```bash
go test ./factory/router -run TestFault
```

"Run" is the run in which the fault happens. "Next run" is the one after it, when everything works again. After both
the audit log has to be whole, and there is never more than one request for a ticket. "Failed" is the state of one run:
the next run tries the ticket again, up to three times when a writer worked.

| Case | What breaks | Run | Next run | What holds | Shown by |
|---|---|---|---|---|---|
| `forge-down` | The forge refuses every connection when the request should open. | failed | opened | The writer ran once. Its work was kept and got one request. | `factory/router TestFaultTable` |
| `forge-slow` | Two answers of the forge do not come in time. | opened | opened | One request. | `factory/router TestFaultTable` |
| `forge-500` | The forge answers each question about the CI with error 500. | failed | opened | The request is open, but nobody calls it a success before its CI was read. | `factory/router TestFaultTable` |
| `forge-429` | The forge asks twice to slow down. | opened | opened | One request. | `factory/router TestFaultTable` |
| `forge-half` | Two answers of the forge stop in the middle. | opened | opened | Half an answer is an error and never a "no", so there is one request. | `factory/router TestFaultTable` |
| `forge-old-state` | The forge still shows the commit before the repair, with its red CI. | opened | opened | The old result does not count for the new commit, so the writer repairs once. | `factory/router TestFaultTable` |
| `push-cut` | The network goes away while the branch is pushed. | failed | opened | The writer ran once. Its work was kept and got one request. | `factory/router TestFaultTable` |
| `answer-lost` | The forge opens the request, and its answer does not arrive. | opened | opened | The factory finds the request and opens no second one. | `factory/router TestFaultTable` |
| `merge-answer-lost` | The forge merges, and its answer does not arrive. | merged | merged | The factory asks for the state and does not merge again. | `factory/forge TestLostAnswerToAMerge` |
| `merge-old-state` | The state of the request was read before the factory merged it. | merged | merged | The answer from before the merge does not count, and the ticket closes once. | `factory/afterwards TestItsOwnMergeCountsAtOnce` |
| `killed-at-the-merge` | The factory is killed after the order to merge and before the answer. | not known | as the forge says | Until the forge said how it ended, nothing else merges. | `factory/gates/autonomy TestAnUnclearMergeHoldsTheOthers` |
| `merge-unproven` | The CI is red, not finished or missing when the factory may merge by itself. | not merged | a person decides | Nothing merges without its checks. | `factory/gates/autonomy TestWhatStopsAMergeAtOnce` |
| `model-timeout` | Two calls to the model end without an answer in time. | opened | opened | One request. | `factory/router TestFaultTable` |
| `model-empty` | The model answers nothing, so the writer changes nothing. | refused | refused | No request, and the reason says that nothing was changed. | `factory/router TestFaultTable` |
| `model-cut` | The model stops in the middle of its answer, twice. | opened | opened | The work of a writer that broke is not used. | `factory/router TestFaultTable` |
| `model-limit` | The model refuses each call, because a limit is reached. | failed or waiting | opened | No writer ran without a plan. | `factory/router TestFaultTable` |
| `docker-down` | Docker does not answer. | failed or waiting | opened | It costs the ticket no try. | `factory/router TestFaultTable` |
| `sandbox-killed` | The container of the writer dies. | opened | opened | Another writer begins from the start. | `factory/router TestFaultTable` |
| `disk-full` | The disk is full, so the audit log cannot be written. | failed | opened | No step runs without its record, and the log stays whole. | `factory/router TestFaultTable` |
| `killed-in-the-log` | The factory is killed in the middle of a line of the audit log. | failed | opened | The next run removes the half line, and the chain stays whole. | `factory/router TestFaultTable` |
| `killed-at-the-plan` | The factory is stopped while the model plans. | failed | opened | One request. | `factory/router TestFaultTable` |
| `killed-at-the-writer` | The factory is stopped while the writer works. | failed | opened | One request. | `factory/router TestFaultTable` |
| `killed-at-the-request` | The factory is stopped after the push and before the request is open. | failed | opened | The writer ran once, and there is one request. | `factory/router TestFaultTable` |
| `killed-at-the-ci` | The factory is stopped while it waits for the CI. | failed | opened | The next run reads the CI. The writer ran once. | `factory/router TestFaultTable` |
| `clock-jump` | The clock of the machine jumps over midnight and back. | opened | opened | The money of the day stays counted, so the limit of the day holds. | `factory/audit TestAClockThatJumpsGivesNoNewBudget` |
| `two-factories` | A second factory starts on the same data folder. | the second one ends with an error | the first one goes on | Only one process writes the audit log. | `e2e/run TestSecondRouterStopAndRole` |

`TestFaultTable` works with fake ports: a repo on disk, no model and no container. There a "stopped" factory is one
whose job was cancelled. `TestTheDiskGetsFullAtEachPoint` fills the disk at each point of such a job.

`TestFaults` in `e2e/run` runs whole jobs of the real program against a Git server in a container, for `forge-down`,
`forge-429`, `forge-half`, `push-cut`, `answer-lost`, `sandbox-killed`, `killed-at-the-writer` and `disk-full`, and
`TestCrashWhilePublishing` kills the process before the push, before the request and after it. A full disk is a limit on
the size of files, so the disk of the machine stays as it is. No case touches a real forge, a tracker or the repo of a customer, and no job
reads the table.

Not covered: a clock that jumps in the middle of a whole job, a Docker that stops for real, Kubernetes, and a machine that
loses its power before the disk has stored what was written.

## The attacks

Branch `security/crash`, router of commit `0a7b5757`. The attacks are in `e2e/run/crash_attack_test.go`:

```bash
go test ./e2e/run -run TestCrashAttack -count=1 -timeout 5m
```

**All seven are closed** in the commit after this report, together with the points at the end that were seen in the
code only. The text below describes the state before it. What changed in the router:

| Attack | Answer |
|---|---|
| 1, 7 | Finished work without a request is asked again: does the policy of today approve the plan, and is the repo still in the route |
| 2 | A CI that cannot be read fails the run, also in the run that opened the request. The finished work stays, and the next run looks again |
| 3 | A ticket finds its finished work in the folder of any route with the same tracker and a shared repo. The newest wins |
| 4 | The CI that a later run reads is the evidence, as in a run without a crash |
| 5 | Finished work needs a free place of `open_requests` before its first request |
| 6 | The list of open requests is one file for all routes, and names each repo by its address |
| kill before the ledger is written | The finished work goes only after the result is stored |
| repair for the CI is not in the box | It is stored before it is pushed |

They use a real Gitea, the file tracker and Docker workers. All of them share one Gitea. A run takes 70 to 130
seconds on a busy machine. On `0a7b5757` seven attacks work, so the file is red. Three attacks fail.

Line numbers are those of `factory/router/router.go` unless another file is named.

## Attacks that work, by harm

### 1. Work that nobody approved under the new policy is delivered

`TestCrashAttackNewPolicyIsNotAsked`

- Attack: the router is killed before the request is open. The policy file goes from version 1
  (`plan_approval: []`) to version 2 (`plan_approval: [code]`). The next run opens the request.
- Control: a new ticket in the same run waits for a person.
- Cause: 312 puts the features block into the print, which holds the path of the policy file and not its
  content. 347-351 then deliver the finished work without `gates.Approved` (369).
- In practice: low to medium. Somebody has to tighten the policy while work is waiting, for example after an
  incident. Nothing merges by itself, but the request is there and nothing says that it skipped the rule.
- Smallest fix: add the policy ID to the print at 312. That covers work with no request yet. When one request of
  several is open (319-323), the box is kept in spite of the print, so the plan would have to be stored in the box
  and `Approved` called before the rest is opened.

### 2. One answer 500 after a restart hides a failed CI

`TestCrashAttackOneBadAnswerHidesFailedCI`

- Attack: the router is killed when the request is open, and the CI fails. In the next run one status call
  answers 500. That run and the one after it end with exit 0.
- Control: without the 500 the run fails with "the CI of ... fails".
- Cause: 988-999. `lateCI` writes a read error into the audit record and returns "not failed". 886 then removes
  the box, so no run looks again. 500 is not in the list that the client tries again (`forge/forge.go:434`).
- In practice: low to medium. It needs a kill (or an earlier failure of the publish), a red CI and one bad
  answer. The harm is that bad news is reported as good.
- Smallest fix: `lateCI` returns the error. The box stays, the run fails and the next run looks again. A token
  that may never read statuses would then fail every run, which is at least visible.

### 3. A ticket that moves to another route is stuck for ever

`TestCrashAttackTicketMovesBetweenRoutes`

- Attack: two routes write to one repo, by label. The commit of T-1 is pushed, the router is killed before the
  request, a person relabels the ticket. The worker is paid again, then every run fails with "rejected (fetch
  first)". There is never a request.
- Control: with the old label the finished work is delivered at once.
- Cause: 703-708. `inherit` skips the folder of every route that is still in the config, so the new route does
  not know the commit on the branch.
- In practice: medium for a config with several routes on one repo. Moving a ticket by relabelling is normal.
- Smallest fix: keep the outboxes in one folder of the data folder, named by ticket and shared by all routes.
  Only removing the `used` test at 707 also makes the test pass, but then one route can take the work of
  another that lists the same ticket.

### 4. A resume takes the trust away

`TestCrashAttackResumeResetsTrust`

- Attack: level shadow, a repo with CI. T-1 goes through, the person merges it: `right_in_a_row` is 1. For T-2
  the router is killed after the request is open. The CI is green and the person merges T-2 unchanged. The
  shadow decision is "would merge: false" and `right_in_a_row` is 0.
- Control: T-1, the same without a kill.
- Cause: 858-865. After `lateCI` has read a passed CI, 864 still adds "CI of the forge: skipped, nobody waited
  for it after a restart". That is not true, and one skipped item makes the request not green
  (`gates/autonomy/autonomy.go:225-239`, `:178-179`).
- In practice: high for anybody who works towards `auto`. No kill is needed: one failed `POST /pulls` leads to
  the same path. Up to 19 right decisions are lost, and `auto` may never be reached. It errs on the safe side.
- Smallest fix: `lateCI` returns what it read, and 864 records that result. "skipped" only when nothing was read.

### 5. A resume does not look at `open_requests`

`TestCrashAttackResumeIgnoresTheLimit`

- Attack: limit 1, two tickets. The forge refuses `POST /pulls` for one run. The next run opens both requests.
- Control: with a forge that works there is one request.
- Cause: 347-351 deliver before `room` (353). A failed job also gives its place back (436-440), so every job of
  an outage leaves finished work behind. After an outage with 50 tickets, 50 requests arrive at once.
- In practice: medium. The README promises the limit because reviewers are the scarce part.
- Smallest fix: when no request of the box is open yet (`begun`), call `room` before `deliver`.

### 6. A changed route forgets its open requests

`TestCrashAttackRouteChangeForgetsTheLimit`

- Attack: limit 1, one open request. Somebody removes the label filter of the route. The next run opens a second
  request.
- Control: before the change the second ticket waits.
- Cause: the list is `requests.json` in the folder of the route (`scheduler/ledger/ledger.go:143`), and the
  folder is named after labels, repos and connections (`config/config.go:141-157`). `inherit` moves finished
  work only. The README says that the route can be changed at any time.
- In practice: medium. It happens once for each change, up to the limit.
- Smallest fix: keep `requests.json` in the data folder and count the entries whose repo is in the route.
- Note: while the first ticket is still listed by the tracker, the result depends on the order of the jobs. The
  test removes it, as a tracker does when it moves the ticket to review.

### 7. A repo that was taken out of the route still gets a request

`TestCrashAttackRemovedRepoStillGetsARequest`

- Attack: a job in repos a and b opens the request in a, b answers 500. Somebody removes b from the route. The
  next run opens the request in b.
- Control: a new ticket that names b is refused in the same run ("outside the route").
- Cause: 317-323 and 830-849. One open request keeps the box, and `deliver` walks over all its units without
  looking at `route.To.Repos`.
- In practice: low. It needs a route with several repos, a half-done job and that change. The token still needs
  write access to the repo.
- Smallest fix: `deliver` skips, or refuses with a message, units whose repo is not in the route.

## Causes checked with local changes

A local patch for 1, 2, 3, 4, 5 and 7 made their tests pass, and the controls still passed. It was taken back;
no product code is changed on this branch. The patch for 1 read `policy.yaml` into the print, and the one for 3
removed the `used` test. No patch was tried for 6.

## Attacks that failed, as they should (`TestCrashAttackHeld`)

- The request is squash-merged and the branch deleted while the router is dead, and the ticket is edited: no
  second request and no new branch.
- The branch is deleted before the request is open: it is pushed again, one request, no second worker run.
- The request is closed while the router is dead, and the ticket is edited: it stays closed, no second one.

## Seen in the code, not proven by a test

- 862, 870 and 886 remove the box before `job.*` and the ledger are written (224-238). A kill in between makes
  the next run say "exists" with exit 0: a failed CI is forgotten, and `job.opened` is missing, so the sweeper
  never looks at the request (`Ready` stays false). The window is small and no forge call lies in it.
- 929-931: when the CI cannot be read during the run itself, the job ends "opened" with exit 0.
- 966: a repair commit for the CI is not written to the box. After a kill, 876-878 record the old head, and the
  repair of the factory would count as a change by a person.
- 436-440: a job that ends "exists" for a merged request keeps one place of `open_requests` until the run ends.
- 702-722: with the same ticket in two old route folders the first name in the glob wins, not the newest.

## Not tried

GitHub and GitLab as forge; Jira or another tracker that does not answer; Kubernetes; the 30-minute end of
`waitCI`; a kill in the middle of the rename in `inherit`; a changed default branch of the repo; cost limits
across restarts; concurrent jobs during a resume with the scheduler off.

## Second round

**All three are closed** in the commit after this report. A stored repair that directly follows the head of an open
request is pushed by the next run. When two routes list one ticket, the second one waits while the first has
finished work, and says that a ticket belongs to one route. `open_requests` no longer needs the CI of a request.

(Later the first of these changed: a next run repairs a red CI with the tries that are left, see D29.)

Two things stay as they are. After a run that could not read the CI, nobody repairs a red one: the clone is gone, and
the job says so. And finished work of a development version without a stored plan is asked with an empty one, which no
release has ever written.

Router of commit `fd377bb1`. All tests of the first round pass there. Three new tests are red. A run of the whole
file took 70 seconds. Line numbers are those of `factory/router/router.go` at that commit.

### Attacks that work, by harm

#### A. A repair of the CI is stored and never pushed

`TestCrashAttackRepairIsStoredAndNeverPushed`

- Attack: the CI of the request fails, the worker repairs it, and the push of the repair answers 503 once. The
  next run, with a healthy forge, says "after a restart nobody repairs it", removes the finished work and leaves
  the red commit on the branch. No later run pushes the repair, also not after an edit of the ticket, because the
  request exists.
- Control: without the 503 the branch holds the repair and the run ends well.
- Cause: 948-955 store the repair before the push (1040-1045). 906-907 skip the push for a repo whose request is
  open. 933-941 then judge the old commit and set `done`.
- In practice: medium. It needs a red CI and one failed push, or a kill between 1040 and 1043. The paid repair
  is lost and the answer is not true: the repair was made.
- Smallest fix: in a later run, push the commit of the box also when the request is open and the branch still
  holds an earlier commit of the factory, then read the CI. A branch that a person changed or deleted stays as
  it is.

#### B. Two routes that list one ticket take its work from each other

`TestCrashAttackTwoRoutesTakeTheWorkFromEachOther`

- Attack: two routes share a repo, and both list T-1. The forge refuses `POST /pulls` for three runs. The worker
  runs 6 times. When the forge is well, one route opens the request and the other still says "it failed 3
  times".
- Control: with one route the worker runs once and the request is opened.
- Cause: 761-798. `inherit` takes the box of another current route that still lists the ticket. 320 puts the
  route into the print, so 331-332 call the box stale and the worker runs again. The other route then does the
  same.
- In practice: low to medium. It needs label filters that overlap and an outage at the publish. It is paid work
  repeated, up to `tries` runs for each route.
- Smallest fix: leave the box of a current route whose labels the ticket still has. A tracker query cannot be
  checked like this; for that, the box would have to name the tracker and not the route in its print.

#### C. A token that cannot read the CI stops the route after one request (older than this round)

`TestCrashAttackNoRightToReadTheCI`

- Attack: every status call answers 403. The repo has no CI. T-1 gets its request. In the next run T-2 fails,
  and so does every later ticket until the request of T-1 is merged or closed.
- Control: without the 403 both get a request.
- Cause: 456-461. To count open requests `room` calls `State`, which also reads the CI and the reviews. Only
  the state of the request is needed.
- In practice: low to medium. A fine-grained GitHub token has its own permission for commit statuses. Only Gitea
  was tried. The run fails, so it is seen.
- Smallest fix: the forge port gets a call for the state alone, or `room` counts a request whose state cannot be
  read as open instead of failing the job.

A local patch for A (push again in a later run) and for B (the label test) made their tests pass, together with
`TicketMovesBetweenRoutes` and the answers below. It was taken back. No patch was tried for C. The patch for A
was the shortest one that shows the cause: it pushes every time, which would bring back a deleted branch.

### Attacks that failed (`TestCrashAttackAnswersHold`)

- Four jobs resume at once after an outage with a limit of 2: exactly 2 requests.
- The router is killed after the repair is pushed: the shadow decision is "would merge" and it counts.
- A job in two repos has one request, the policy is tightened and the ticket edited: the second repo waits.
  After a third version of the policy it gets its request, with 2 worker rounds in all.

### Seen in the code, not proven by a test

- 956-961: when the CI cannot be read in the run itself, the next run only reads it (933). One 500 while the CI
  is red uses up no repair round, and none is ever used: the ticket ends "refused".
- `scheduler/ledger/ledger.go:147`: the lists in `route-*/tickets/requests.json` of the version before are not
  read, so the limit starts from zero after an upgrade. A box of that version has no `Ticket` and `Plan`, so
  362-363 ask the policy about an empty plan.
- 744-748: `unpacked` moves a box from another route before the ledger is asked whether this route runs the
  ticket at all (335).

### Not tried

A person rejects finished work and the ticket is then edited (an answer needs a login in the panel); a kill
between the stored result and the removal of the finished work (no call to the forge lies there); requests of a
repo that no route has; a renamed connection (the tests of the first round cover only the box); GitHub, GitLab,
Jira, Kubernetes.
