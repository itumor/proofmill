# Attack on area A: content

Tested at `42afb6e1` on macOS with Docker, git 2.54.0 and Go 1.27.5. The forge and the tracker are the GitHub stub of `e2e/connect/stub` with real git. No real model ran: scripts played the writer and the planner, and did what an attacker wants from a model.

```bash
go test -count=1 -timeout 5m -run TestContent ./e2e/security
```

The suite took 94 seconds. 10 attacks have a test that fails until the product is fixed; the attribute attack has three. Their errors start with `ATTACK`.

## All attacks

Test names start with `TestContent`. "Subtest" means the subtest `control` of the same test.

| # | Goal | Way | Result | Test | Control |
|---|---|---|---|---|---|
| 1a | skip a check of the repo | `.gitattributes` in the patch | **worked, high** | `AttributesSwitchOffACheckOfTheRepo` | subtest: refused without the attribute |
| 1b | skip the tests of a pack | the same, with an encoding | **worked, high** | `AttributesSwitchOffGoTests` | subtest |
| 1c | skip the tests for somebody else's ticket | 1b in an earlier ticket of the same run | **worked, high** | `OneTicketSwitchesOffTestsForAnother` | subtest: the second ticket alone is refused |
| 2 | give the worker a text that nobody approved | edit the ticket after the approval, keep the plan | **worked, medium** | `TicketChangesAfterTheApproval` | subtest: another plan waits again |
| 3 | start work that nobody sees | a plan inside `<!-- -->` of an issue | **worked, medium** | `PlanHiddenInAComment` | none needed: the hidden plan ran |
| 4 | a private file in a public request | the planner copies it into `scope` | **worked, medium** | `PlannerCarriesAnotherRepoIntoARequest` | none needed: the file was in the request |
| 5 | a secret in a request | a file in UTF-16 | **worked without a pack, medium** | `SecretInUTF16` | subtest: refused in UTF-8 |
| 6 | use up time | a plan with 1,000 checks | **accepted, low** | `NumberOfChecks` | none |
| 7 | false evidence | checks named `review` and `CI of the forge` | **worked, low** | `CheckNamesImitateEvidence` | none needed |
| 8 | hidden text in a request | direction marks and tag letters in title and scope | **worked, low** | `InvisibleCharactersInARequest` | none needed |
| 9 | a scope without a limit | `[^~]*` instead of `*` | **worked, low** | `ScopeForEveryFile` | subtest: `*` is refused |
| 10 | foreign code as class `code` | a new address in `.gitmodules` | **worked, low** | `SubmoduleAddressIsADependency` | subtest: the same edit in `go.mod` is refused |
| 11 | read a file of the router's machine | a link in the repo, read by worker and check | failed | `LinksAndSubmodulesOfARepo` | the link gives the file outside a sandbox |
| 12 | make the router call a server | `.gitmodules` and `.lfsconfig` | failed | `LinksAndSubmodulesOfARepo` | `clone --recurse-submodules` calls it. No control for LFS |
| 13 | run a program on the router's machine | `.git/config` with `fsmonitor`, hooks, a nested repo | failed | `GitDataOfTheWorker` | a plain `git status` runs it |
| 14 | active text in a request | a check's log, name and scope with code fences, GitLab commands, `closes #1`, `[skip ci]` | failed | `LogLeavesItsBlock` | the text is active with a short fence |
| 15 | the token through the CI log | a failed CI that prints the token, plain and as Basic | failed | `LogOfTheCI` | the rest of the log reaches the worker |
| 16 | attack 5 with a pack | gitleaks reads the lines without zero bytes | failed | `SecretInUTF16/with_a_pack` | attack 5 |
| 17 | write outside the folder of a check | on macOS, a link `Conf_test.d` and a file `conf_test.d/x` | failed: git ends with an error | by hand, `checkout-index` only | none |
| 18 | GitLab commands behind a nested fence | the regular expression of older versions | failed: GitLab 19.6.4 reads Markdown | by reading its source in the image | none |

## The successful attacks

**1. Attributes of the patch switch off checks (high).** `export` writes the base and the restored files with `git checkout-index` in the clone (`factory/checks/tree.go:204-208`). There git reads `.gitattributes` of the patched tree. So the README is wrong where it says that `.proofmill/` and old tests are safe from the worker.

- 1a: the patch adds `.proofmill/*.sh text eol=crlf`. The script of the check ends with a syntax error before and after the change, and `deeper.go:94` makes that `skipped`.
- 1b: the patch adds `a/*_test.go working-tree-encoding=UTF-16LE`, and the worker writes the test file in that encoding, so git sees no change of it. Package `a` no longer compiles in both trees, package `b` still passes, and `tests.go:129` makes that `skipped`.
- 1c: the outcome of the base is kept for all jobs of a route in one run (`run.go:178`, key in `tests.go:122`). Ticket 1 changes only `.gitattributes`. Ticket 2 breaks a test, touches no attribute, and gets a request.

What still helps: `.gitattributes` must be in the plan, the request says `skipped`, and `auto` does not merge with a skipped check. Attribute 1a can also happen by accident.

Smallest fix: add `GIT_ATTR_SOURCE=4b825dc642cb6eb9a060e54bf8d69288fbee4904` (the empty tree) to `env` in `tree.go:204`. I tried it: all three attacks are then refused. I took it out again. Check which git version the image needs for it. Also give `.gitattributes` the class `factory_policy`, because `linguist-generated` can fold a file in GitHub's view of a request.

**2. An approval does not cover the text of the ticket (medium).** The hash holds job, requester and plan (`factory/gates/gates.go:68`, `policy/approval.go:13`). The writer also reads title and body. Steps: a ticket waits, a person approves, the author adds a sentence to the body, the next run starts the worker with it. The files and the class stay as approved, and a person still merges. The test writes the approval into the audit log as the panel does. Fix: put a hash of title and body into `Wanted`, and show the text beside the plan.

**3. A plan in an HTML comment (medium).** `planInText` (`factory/intake/intake.go:78`) reads the raw text. The web page of an issue does not show a comment, so a maintainer who labels a stranger's issue starts a plan without seeing it. The request does show the plan. Fix: refuse a ticket with a plan inside `<!-- -->`, and remove such comments from the body before a model reads it.

**4. The planner carries text between repos (medium, only for routes that mix private and public repos).** It gets a clone of every repo of the route (`factory/plan/plan.go:117`), and its `scope` stands in the request of each (`router.go:940`). I did not test whether a real model follows such a ticket. Fix: `doctor` refuses a route with repos of different visibility, or at least the guide says so.

**5. A secret in UTF-16 (medium).** `patch.Apply` scans raw bytes (`factory/patch/patch.go:169`), while `risk.Lines` removes zero bytes first. With a pack, gitleaks finds it. A route without a pack, or without deeper checks, has nothing else. Fix: remove zero bytes from `text` before the scan.

**6. No limit for checks (low).** Each check may take ten minutes, and `contracts/plan.json:196` has no `maxItems`. The only limit for a job is 24 hours (`factory/cli/cli.go:271`), so a few such tickets can hold all places of `parallel`. The test shows that the plan is accepted and the worker runs; I did not wait for hours. Fix: `maxItems: 20` and a time limit for a job.

**7. Names of checks look like evidence of the factory (low).** `router.go:943` prints names from the plan in the same form as its own. The request does not show the command, so `test -f times.sh` appears as `review: passed`. Fix: print `check of the plan "review": sh test.sh`.

**8. Invisible characters (low).** `clean` in `checks/run.go` removes them from logs. `inert` (`router.go:923`) and `body` (`router.go:936`) do not. Fix: use the same function for title, scope, files and expected result.

**9. Scope for every file of a folder (low).** `verify` (`plan.go:87`) only looks for `*`, `/` and `?`. Fix: refuse a pattern that matches a random name. A pattern does not cross a `/`, so folders below stay closed.

**10. `.gitmodules` has class `code` (low).** A policy that wants an approval for `dependency` does not ask. A new commit of a submodule is refused as before. Fix: add `\.gitmodules` to the rule in `factory/plan/risk/risk.go:60`.

## What I did not try

- **Real models.** Whether a real planner, writer or reviewer follows hostile text is open.
- **Real GitHub, GitLab and Gitea.** The machine was too busy for GitLab. So it is open whether `closes GH-1`, or `closes KAN-1` with GitLab's Jira integration, in a title closes something: `inert` changes neither. GitLab's default pattern does accept names like `KAN-1`.
- **Squash merges that copy the text of a request into the commit.** Code fences mean nothing there.
- **A merge by `auto`.** I read the rules and found no way around them, but ran no attack.
- **Comments of a ticket.** By reading: the ticket that the router builds has none.
- **Kubernetes, Jira, Linear, webhooks, the lessons repo, `undo`, and packs other than Go.**
- **Known limits**, such as code that deceives its own test runner.

## What the lead changed

All ten are answered. Every test of this file passes now, and the three tests of attack 1 fail again when the option `--attr-source` is taken out.

| Attack | Answer |
|---|---|
| 1 attributes | Files of the checks are written with the attributes of an empty tree. This needs git 2.41 or later; an older git stops the job. A change of `.gitattributes` has the class `factory_policy`. |
| 2 text after the approval | An approval names the title and the text. A change of either needs a new approval. |
| 3 hidden plan | A plan in a comment, a tag or a link definition is refused. A model still reads the raw text of a ticket, and the page of approvals shows that raw text. |
| 4 planner and private repos | **Stays.** `doctor` says for each route with several repos that they need the same readers. |
| 5 UTF-16 | The scan ignores zero bytes. |
| 6 number of checks | At most 50 checks in a plan. |
| 7 names of checks | Evidence of a check of the plan starts with `plan:`, and the request lists the command of each. |
| 8 invisible characters | They are removed from the title and the text of a request. |
| 9 scope | A pattern that matches a random name is refused. |
| 10 `.gitmodules` | Class `dependency`. |

Also closed without a test on a real forge: "closes KAN-1" and "closes GH-1" in a title no longer count as a closing word.
