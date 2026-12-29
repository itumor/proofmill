# After: what happens after a merge, memory, extend, undo, overlay, MCP

Real here: Gitea and GitLab CE in containers, Docker sandboxes, git, a small HTTP service as the
release. The model is a stub, so nothing here says how good a real model uses a lesson.

## The table

Names in the column "shown by" are tests; `L` is `e2e/learn`, the others name their folder.

| Claim | Shown by | What was seen | Control that fails | Result |
|---|---|---|---|---|
| Life of a numbered Gitea ticket: request, merge by a person, broken pipeline of main, draft revert | L `TestLifeOfANumberedTicket` | the job is `factory-<repo>-1`; `lesson propose` takes that name, and the draft takes the change back | by hand: the same test on the code before this round fails | fixed |
| A bare number gets a helpful answer | same, afterwards `TestFindJob`, cli `TestRevertedNamesTheJob`, mcp `TestServe` | `undo 1`, `after-merge 1`, `lesson propose 1`, `reverted 1`: "did you mean" with the full name | a number that no job has (`TestFindJob`) | fixed |
| Broken pipeline of main, broken release | L `TestMainPipeline`, `TestBrokenReleaseLeadsToARevert` | one draft, never merged; again: nothing new | `TestHealthyReleaseIsLeftAlone`; no answer reverts nothing | proven |
| The draft takes back the whole request after merge, squash, rebase, fast-forward | afterwards `landed_test.go`, L, connect `TestGitLabReverts` | the files on the revert branch are those before the merge | old code took back one commit of two | fixed |
| Reverts and `undo` on GitLab CE | connect `TestGitLabReverts`, 6 merge styles with two commits | draft, right tree, second time nothing new | a Reporter is refused; a green branch pipeline is not "healthy" | fixed |
| Argo CD on kind | L `TestArgoCDReleases` | not run, see "Unproven" | | UNPROVEN |
| Autonomy opens after 20 real jobs and an exercise, and a revert locks it | L `TestARevertLocksAutonomyAgain` | 22 jobs on Gitea: request 21 is merged by the factory, main breaks, a draft revert, the class locks even while a freeze forbids the draft, request 22 waits for a person | request 21 against 22: same config, class and green CI | proven |
| `undo` over several repos, reverse order, twice | L `TestUndoRevertsAllReposInReverseOrder`, `TestUndoOfANumberedJobOverTwoRepos` | second merge first; twice: the same drafts | nothing merged: refused | proven |
| `undo` after a conflict, a person's change, a secret, without rights | L `TestUndoStopsWhenAPersonIsNeeded`; two repos: `TestUndoOfANumberedJobOverTwoRepos` | no repo gets a draft when one cannot be reverted; viewer and an unknown job are refused | once the person takes the change back, the same `undo` works | proven |
| A lesson from a refused job, reviewed, merged, used, replayed | L `TestALessonFromARefusedNumberedJob` | the next job passes because of it | an unmerged lesson is not used (`TestMemoryKeepsTheUsefulLesson...`) | fixed |
| `lesson replay` keeps a useful lesson and proposes to remove a harmful one | L `TestMemoryKeepsTheUsefulLesson...` | a request that removes the file | the useful one stays | proven |
| Hostile lesson text: secrets, hidden characters, orders, 4 KiB | L `TestHostileLessonText`, memory `TestHiddenTextIsNoLesson`, `TestTheSizeOfALesson` | refused, or kept as fenced text in a draft; no job ran with a merged hostile lesson | 4096 bytes pass, 4097 do not | proven |
| All 13 ports as external programs in one job | L `TestEveryPortCanBeExternal`, `TestAnExternalPortCanStopTheJob` | each program is called; the "no" of 11 stops the job, the one of `after_merge` drafts a revert; a "no" of `audit` is not tested | exit 10 is tried again | fixed |
| A fresh agent writes all 13 with only the guide | by hand: agent with the binary only | 13 programs pass `kit check` | each planted defect is found, each good input passes | proven |
| Programs that hang, crash, print rubbish, 100 MB, binary patches | attacker, provider tests | an error that says what is wrong; hanging and too much output name program and limit | provider `TestCall`: a good program | fixed |
| The mirror of the audit log notices a changed local log | provider `TestTheMirrorSeesAChangedLog` | stops, copies nothing | a longer log is copied on | proven |
| MCP gives no more than the role, and every tool call is logged | L `TestMCPGivesNoMoreThanTheRole`, mcp tests | viewer cannot start; unknown tools and bad arguments are logged | operator can | fixed |
| An overlay only makes the base stricter | L `TestTheOverlayExample` (8 ways), config tests | refused with the reason | the unchanged example loads | fixed |
| An overlay cannot take secrets of the base | config `TestAnOverlayCannotSendTheSecretsOfTheBase` and two more | refused when the config loads; by hand: the second server got nothing | a secret of its own | fixed |
| Freeze days | L `TestTheOverlayPolicyStopsAJob` | nothing reaches the forge; a typing error refuses too | another day | proven |
| Another factory as the engine | L `TestAnotherFactoryAsTheEngine`, `TestABadPatchFromTheEngineIsRefused` | its patch gets all checks again | five bad patches | proven |
| Settings and commands of `learn/README.md` | read line by line against code and tests, then by the attacker | wrong sentences corrected (`3bbe35c5`) | | fixed |

## Mistakes, and what holds them now

What a user would have seen, commit, test.

1. **A revert of half a change, or none.** After a fast-forward only the last commit was taken back. A squash next to a later change counted as "not merged". On github.com and gitlab.com without a `url` the job was not found. An exercise hid a real failure that came later. `21e84de0`, `290b50fe`, `landed_test.go`.
2. **No lesson from a job with a number.** `lesson propose` always failed on Gitea, GitHub and GitLab, and stored an empty ticket on Jira: it asked the tracker for the name of the job, the same mistake as D24. It also let text through that no reviewer can see. `b2900536`, `a88efcb6`, `TestLifeOfANumberedTicket`, `TestHiddenTextIsNoLesson`.
3. **A merge without a last question.** The factory merged alone although the company's policy had changed since the start. `d8d9a2af`, `TestThePolicyIsAskedBeforeAMerge`.
4. **Flags behind the command were ignored**, although the docs write them there. `d8d9a2af`, `TestFlagsBehindTheCommand`.
5. **External programs got less than built-in ones**: files missing by `.gitattributes`, no list of protected tests, a plan in the ticket ignored, edited tickets not seen, the reviewer could be the writer under another spelling. `3e86e671`, `real_test.go`.
6. **A broken main on GitLab looked healthy** when the branch of the request was green. `697824e0`, `TestCommitCI`, `TestGitLabReverts`.
7. **Part of a secret in an error message**, because the text was cut before the secret was removed. `deb0e74e`, `TestACutErrorShowsNoPartOfASecret`.
8. **Secrets of the base reached an overlay**: through the engine's variables (`977b8fe5`), and by naming the same reference for a server or program of its own (`dd6a4db2`). `overlay_test.go`.
9. **Anybody could report a practised revert.** A viewer, or no known role, could meet one of the two conditions for merges without a person. `dd6a4db2`, `TestRevertedAsksTheGates`.
10. **Refused MCP calls left no trace**, and a token of the factory in an argument was logged in clear. `535138d0`, `TestARefusedCallLeavesATrace`.
11. **A patch with a NUL byte became a request** that a forge shows only as "binary". `535138d0`, `TestAPatchWithBinaryDataIsRefused`.
12. **A good release was called broken** when the address had no `http://`. `doctor` now also finds targets of an unknown repo, a memory repo without an owner, a second YAML document and a gate that does not answer. `dd6a4db2`, `TestMistakesThatDoctorHasToFind`, `TestDoctorAsksTheGate`.
13. **A forge that repeats its pages kept us asking for ever.** `dd6a4db2`, `TestStatusesWithoutAnEnd`.
14. **Messages without a next step**: exercise before the sweep, unknown lesson, extra words, provider errors, `kit guide` without a config. `e75c81a8`, `69c25d81`, `96e86864`, `7cc608cd`, `535138d0`, `TestAnExerciseBeforeTheSweepSaysSo`, `TestAReplayOfAnUnknownLesson`, `TestTheGuideNeedsNoConfig`, `TestMessagesThatHelp`, `TestExtraWordsAreRefused`.
15. **A wrong merge stayed trusted during a freeze.** With a policy that refuses new work, `after-merge` and `undo` stopped before the class was locked, and the factory merged the next request alone. `15c9deeb`, `TestAFreezeDoesNotHideAWrongMerge`, `TestARevertLocksAutonomyAgain`.
16. **A file beside an overlay replaced a gate of the base.** `exec:sh gate.sh` of the base ran the `gate.sh` in the overlay's folder and gave it the secret of the base. `b57572a6`, `TestAProgramOfTheBaseRunsInItsFolder`.
17. **My own fix 8 had holes**: a link, capital letters or `exec:cat FILE` still named the secret file of the base. `b57572a6`, `TestAnOverlayCannotNameASecretFileInAnotherWay`.
18. **`doctor` missed** a lessons repo that does not exist and addresses that nobody can ask, and refused a file that ends with `---`. `b57572a6`, `TestDoctorLooksForTheLessons`, `TestMistakesThatDoctorHasToFind`.
19. **Bytes that are no UTF-8 changed silently** in the patch of an external sandbox; unreadable MCP calls were not logged. `15c9deeb`, `TestBytesThatAreNoTextAreRefused`, `TestARefusedCallLeavesATrace`.

A test that hid something: `TestUndoRevertsAllReposInReverseOrder` used a ticket that already held a
plan, and passed only because an external planner ignored such a plan (mistake 5). After that fix it
failed every time, 12 of 12. Its ticket has no plan now; what it asserts is unchanged.

## Choices made without an answer

- `reverted` asks the policy like a cancel, `reverted --practised` like a start, so a policy can freeze
  new work and still let a person report a wrong merge. The example of Harbor Lantern freezes both.
- An overlay that names a secret of the base is refused, not warned.
- A plan in a ticket wins over an external planner, as `config.md` says.

## Unproven, open, and limits

- **Argo CD on kind: UNPROVEN.** The slot `big` needs 6 GB of free disk. The Mac had 3 to 6 GB for the
  whole night, and other sessions waited too. Needs: the slot, then the third command below. What the
  watcher reads from Argo CD is covered only by a small HTTP server (`TestArgoCD`, afterwards).
- **GitLab: all six merge styles passed on `697824e0`, not on the last commit.** Later changes there: the
  question to the policy before a draft (`15c9deeb`). The control, the same test on `764b086c`, did not
  get the slot either. Needs: the fourth command, once here and once there with the test file copied.
- `./e2e/learn` ran whole on `15c9deeb`: 19 passed, Argo CD was skipped, and two failed because their
  text was older than fix 15. Both are corrected and passed on `f333cb34`, which changes only tests.
- Two fresh attackers with only the program and the docs found mistakes 8 to 13 and 15 to 19. Most
  of their scripts were run again after the fixes and failed; the freeze, the endless pages and the bytes
  that are no text are held only by the tests named above. The fixes 15 to 19 saw no third attacker.
- The second one saw two more things, not changed: `--role viewer autonomy` lets the factory merge a
  class that is unlocked (`--role` is documented as no security boundary), and a new executable file
  in a job of class `docs` ends with the misleading message "already exists in working directory".
- The 13 programs of the fresh agent ran in `kit`, not in a whole job. The whole job uses our own.
- An overlay whose own program opens a secret of the base is not found. Documented in its README.
- A secret in another form (base64), and a password inside a URL, is not recognised in the answer of a
  program or in an MCP argument. The guide and `learn/README.md` say so for coded ones.
- Gitea and GitHub cannot tell a status of the branch from one of main after a fast-forward. Documented.
- Gitea's CI status `warning` counts as failed. Not changed: nobody could say what is wanted.
- `run` treats only exit code 1 of the orchestrator as an error. No way to reach another one was found.
- Not changed, small: `undo JOB --practised` gives the usage text (the flag comes first); `undo --practised`
  on an unmerged job writes a record that does not count; `kit check` does not prove that cancel stops running
  work; an MCP batch is refused although the protocol of 2025-03-26 has it.

## Show it again

```bash
export GOFLAGS=-p=3
go test ./factory/...
scripts/slot.sh docker go test -count=1 -timeout 30m -v ./e2e/learn
PROOFMILL_LEARN_KIND=1 scripts/slot.sh big go test -count=1 -timeout 25m -v -run ArgoCD ./e2e/learn
PROOFMILL_E2E_GITLAB=1 scripts/slot.sh big go test -count=1 -timeout 30m -v -run TestGitLabReverts ./e2e/connect
```
