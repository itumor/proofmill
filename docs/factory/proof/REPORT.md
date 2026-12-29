# Report of the proof round, 2026-12-29

Question: do all features work end to end? Five sessions tried each feature again as a user, on real
servers in containers, with fresh attackers. The lead joined their fixes and ran everything again on
the joined code. Details and commands: [tickets](tickets.md), [engine](engine.md),
[quality](quality.md), [people](people.md), [after](after.md).

**Answer: everything that can be tried on this machine without a paid key or an account works on the
joined code. That is not 100 %.** The list below names what is missing.

The round was needed: about 80 mistakes were found and fixed although all tests had been green. The
five reports name the test that holds each one. Most came from samples that were easier than real life.

## The run on the joined code

| Suite | Result | Time |
|---|---|---|
| Unit tests of `factory`, `cmd` and `contracts/check.py` | passed | |
| `run` | 36 passed | 7 min |
| `judge`, with the attacks | 30 passed; TestPytest passed in a run of its own, with an image that has pytest | 19 min |
| `connect` | 15 passed; TestLive skipped its five live services | 12 min |
| `learn` | 21 passed | 11 min |
| `govern` | 6 passed | 12 min |
| `security` | 20 of 21 passed, and all 21 after a fix, see below | 8 min |
| skeleton | 1 passed | 9 min |
| Argo CD on kind | passed | 3 min |
| Sandbox, guard and chart on kind | 3 passed | 3 min |
| GitLab CE: whole jobs and pairs, 15 parts | passed after a fix, see below | 1 min |
| GitLab CE: reverts after six styles of merge | passed three times in a row after a fix, see below | 1 min each |

The numbers count top-level tests. The times include the wait for a free slot. The tests for GitLab and
Kubernetes are skipped inside their normal suites and have their own lines here.

Which code: the seven suites ran on `9efcc54a`. After it only the panel changed (`5bc9ac74`), and `security`,
`govern` and the tests of the panel ran again on that. Argo CD, kind and pytest ran on `f9b5e756` and the
GitLab lines on `1940695e`; what changed after them is the panel, and for the first three also the reading
of GitLab requests.

## Mistakes that would have hurt most

| Before | Session |
|---|---|
| A new label or limit threw away an approved plan. It was planned, paid and asked again | tickets, engine |
| 11 of 12 defects in repos with subfolders, workspaces or values for production got through | quality |
| A configured reviewer that could not work was skipped, and the request opened without a review | quality |
| `undo` took back one commit of two after a fast-forward | after |
| A viewer could report a practised revert, which is half of what unlocks merging without a person | after, people |
| An overlay could send the secrets of the base to a server of its own | after |
| Two people answered one plan in the same moment, and both were told that it counts | people |
| `run --config other.yaml` ran the config of this folder | people, quality, after |
| `lesson propose` never worked on GitHub, GitLab and Gitea | after, tickets |

Found by the lead in the last GitLab run: GitLab's list of requests can show an old commit for minutes,
and the factory looked its requests up there. No job was harmed, because the router uses the commit it
judged. The factory now reads the request itself (`TestGitLabListIsOld`). Before that, the test of the
reverts hung in four of six cases, then in two when it ran alone. One more check in the GitLab test was
older than a change made on purpose and is corrected.

The last run of `security` found a mistake that the lead had made an hour before: after an answer the
panel opened the page of the job, and a job with nothing but a waiting plan in the log had none. The answer
counted, but the person read "No such job" (`TestApprovals`).

## What the join changed

Several sessions fixed the same mistake in their own way. Kept is:

- One parser for flags behind `doctor`, `run` and `audit`. `doctor` names the problems that all sessions found, each once.
- An approved plan lives until the text of the ticket, the plan in it or the list of repos changes.
- A plan replaces an older question of the same ticket. Two tickets on different servers never replace each other.
- The question to the policy after a job is recorded as `gate.follow_up`, so the panel does not show the job as running.
- `undo` refuses a request whose address names another repo. Only a forge that is a program of the company may use other addresses.

## The panel in the browser

Checked by the lead with the sample jobs, as approver, operator, viewer and requester: every page and
link (46 addresses, no error, no missing label), search, the four filters, the filter of the log, a job
that moves while the page is open, approving by keyboard only, logout, dark colours, and 390 pixels
width without anything too wide. A viewer gets 403 for starting a run and for reporting a revert, and
sees no button. A plan that was answered elsewhere: the open page says so, and a late "Approve" gets 409
and is not recorded. Reporting a revert changes the job. When the panel stops, an open page says so.
Starting a run is not in the sample panel; `govern` TestPanel does it against a running factory.

Found and fixed there: the cost chart stood at the right of a wide screen beside an empty half; after an
answer the page did not confirm it, now it shows the job; the sample data contradicted itself twice.

Limit: a login always ends on Jobs, not on the page that was asked for.

## Not proven

| What | What it needs |
|---|---|
| How well a real model plans, writes and reviews; the exam of ten issues; a real issue of this repo | a key of the Anthropic Console with credit in `PROOFMILL_ANTHROPIC_KEY` |
| GitHub.com, GitHub Enterprise Server, Jira Cloud, Jira Data Center, Linear | test accounts, variables in `docs/factory/connect/README.md`. Proven only against copies made from the public documents |
| Other login providers than Dex; the panel behind a real TLS proxy | an account and a client there; a proxy |
| Terraform with a cloud provider | a test account |
| Claude Code as the harness; Bedrock and Vertex | terms accepted by a person; accounts |
| gVisor on a Linux host and on amd64; other network plugins than the one of kind | such machines |
| `helm rollback` over a change of the data layout | a second released version |

Known limits that stay by choice are in the five reports. The most important ones:

- The planner names the risk class, and the ticket is its input. Only paths that the factory knows, such as
  `iam/`, CI files and migrations, raise the class by themselves. Who needs more sets `plan_approval: [all]`.
- A new test that replaces an assert function, and a check of a plan that is too weak, still get through.
- `--role` at the terminal prevents mistakes and is no security boundary. The login of the panel is one.
