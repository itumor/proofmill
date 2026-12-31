# Decisions

## D1. Base: keep Sortie (DECIDED 2026-12-28)

Pinned: `github.com/sortie-ai/sortie` at `ae6062fd7ffc42fa7cfb457545e74f23c97b4c76` (Go module checksum `h1:bP2WQpXunO0jEsjenKQxoyjXBPNl9RLSV6k1TlnzHFM=`), Apache-2.0, 138k lines of Go plus 296k lines of tests. Its history is merged here, with the remote `upstream` (pushing to it is disabled).

Evidence, all in containers without credentials:

1. The pinned commit builds, and one job runs with the mock agent.
2. Trial: a container agent plus a publish step, 8 lines in `internal/orchestrator/worker.go`. A good change was pushed and handed over. A fake secret and a file outside the plan left no branch and no handoff. The worker had uid 65532, no network and none of the router's variables. Sortie's orchestrator tests passed.
3. What we kept is smaller than the trial. One adapter, `internal/agent/factoryjob`, runs the whole job as one turn, and a failed job is a failed turn. **The orchestrator has no change.** Outside new files, only one line of `cmd/sortie/main.go` differs, plus `go.mod`, `go.sum` and `.gitignore`.

The trial also showed a trap: a refused patch stays staged in a reused workspace and breaks the retry. The factory therefore makes a new clone for each run.

The notes below come from reading the source before the trial.

Why it looks like a fit without rewriting the orchestrator:

| Need | What the source shows | Expected change |
|---|---|---|
| Agent in a container | `domain.AgentAdapter` has three methods (`internal/domain/agent.go:486`), chosen by name from a registry | New adapter package, orchestrator untouched |
| Agent without credentials | Local adapters start from `os.Environ()` (for example `internal/agent/codex/codex.go:482`) | The container adapter does not use that path |
| Router checks before the push | Go code never pushes and never opens a request. A shell hook, `after_run`, does it, and its failure is only logged (`internal/workspace/lifecycle.go:242`) | New publish step before the final `report` in `RunWorkerAttempt`, one new result field, one new condition beside `evidenceWithheld` in `internal/orchestrator/exit.go` |
| Open a request | `domain.SCMAdapter` can read, merge and delete a branch. It has no "open" method | Add it to the GitHub, GitLab and Gitea adapters |

Gaps confirmed in the source: a self-review that ends at its limit is still reported as a normal exit (`selfReviewStatus = "cap_reached"` in `worker.go`), only `bypassPermissions` is accepted (`internal/agent/claude/validate.go`), and prices load from raw.githubusercontent.com by default (`internal/pricing/download.go:37`).

Main risk: `internal/orchestrator` is 29k lines and one worker function is over 1,200. Merging from upstream will conflict there, so our changes should stay in few places.


## D2. Contracts
One JSON Schema file per port. Each verb has an `in` and an `out` shape. Unknown fields are rejected, so a credential cannot travel to a sandbox and the writer's reasoning cannot travel to the reviewer without a visible contract change.

## D3. Config rules that a schema cannot express
`doctor` must enforce these: sandbox, gates and audit cannot be off without `--unsafe`; connection names in routes exist; `order` lists the same repos as `repos`; harness and model server speak the same API; protected classes stay at `propose`. The schema only allows adding protected classes.

YAML trap: YAML 1.1 parsers such as PyYAML read the key `on` as `true`. The Go loader needs a test for this, and the overlay guide should mention it.

## D4. Isolation of this machine
Docker, Kubernetes and git run with their own empty configuration, so no existing login is used. No global git hooks exist, so none are bypassed. Existing containers and clusters are not touched.

## D5. Source download
GitHub was slow (about 50 KB/s), so the pinned commit came from the Go module proxy. Compared with the git clone (3,916 commits) at the same commit: no file differs. The proxy copy only lacks `tools/qualify`.

## D6. How the factory sits on Sortie
Our code is in `factory/`, `internal/agent/factoryjob`, `contracts`, `e2e` and `cmd/sortie/proofmill.go`. The binary is the orchestrator with a second name: called `proofmill`, it reads `factory.yaml`, writes Sortie's workflow file for each route and starts the orchestrator in the same process. Limits map to Sortie's: `parallel`, `usd_per_run`, `usd_per_day`, and one session for each job, because repair rounds run inside the job.

The Go module keeps Sortie's path, because renaming it would make every merge from upstream conflict. It must change before anything is published. The price table download is off.

## D7. The router computes the patch
The sandbox contract says that a patch comes back. The Docker provider receives the worker's files, and the router makes the patch from them with its own git, without configuration, hooks or filters. The patch is then applied to a clean clone and the result is checked, not the text. A worker image therefore needs only `sh` and `tar`.

## D8. Known limits
- `run` does one poll of each route and ends. A route that cannot start does not stop the others.
- The audit log is a JSON Lines file with a hash chain; several processes may write to it. Sortie's own state stays in SQLite.
- Sandbox, gates and audit can be switched off only with the start flag `--unsafe`, and every page and report then says so.
- The role from `--role` prevents mistakes and is no security boundary. The login of the web panel is one. Whoever has a shell as the factory's user can read its secrets, so there is no command to approve a plan.
- Code under test could still fake its own result, so hidden tests stay necessary (feature 6).
- After a repair because of the forge's CI, the text of the request still shows the evidence of the first push. The audit log has all rounds.

## D9. Commit identity
This repository uses `proofmill <proofmill@localhost>` in its local git config, so that no private or employer address ends up in a history that may become public.

## D10. Sortie code on this machine
Until D1 it ran only in containers. The end-to-end test now runs the joined binary on the host, with an environment that contains only `PATH`, a temporary `HOME`, the Docker address and one throwaway token.

## D11. Ports in Go
`factory/ports` has one Go interface for each port that the router calls. A provider registers itself in an `init` function, and `factory/all` links it in. The router, the config loader and the command line know no provider, so workstreams add packages and do not edit the core. Subcommands register in `factory/command`.

Our code is not below `internal/`, because a test of Sortie applies its own house rules to everything there (for example one helper for every process start). Moving out was better than changing that test.

## D12. Security of the check step
Checks see the patched files as a copy in a sandbox. What the router commits is the staged patch it judged itself, so a check cannot change it.

## D13. What came out of joining the workstreams
- An acceptance check may name its repo. Without a name it runs in every repo of the plan, and a repo without any check is refused.
- Titles of tickets get an invisible space after `#`, `!`, `@`, `[` and inside `://`, because `closes #1` in a title closed another issue on a real Gitea.
- A ticket moves on in the tracker only when there is a request. Before, a plan-only job moved it to "In Review".
- `connections.<name>.path` is a folder only for type `file`. For trackers it is the project, and an overlay leaves it alone.

## D14. Defaults that the workstreams chose
- **A machine may merge only documents and program text.** YAML, JSON, Terraform, scripts and lock files always need a person, and so does a repo without CI. A list of dangerous patterns alone had gaps.
- **OpenTofu instead of Terraform** in the pack, because Terraform is under the BUSL.
- **The reviewer sees the ticket and the diff, not the plan.**
- **A model call without a price stops the run**, because a limit cannot be checked without one.
- **A requester whom the policy file does not name** cannot get a job approved.
- **Lessons live in a repo of their own**, so a change to the code cannot add one.
- **On GitHub, GitLab and Gitea a status is a label**, and polling alone is enough.

## D15. What joining Run, Judge and Govern changed
- **A waiting ticket keeps its plan.** A person approves one exact plan, so the ledger stores it, and the factory does not ask a model for a new one in the next run.
- **A request that was open when the router stopped is followed to its end.** The next run reads the forge's CI for it. When the CI fails then, no repair round is left, and a person takes over. (D29 changed the last sentence.)
- **`limits.open_requests` counts the open requests in the repos of a route**, whichever route opened them. A job for several repos may go over it by the number of its repos minus one.
- **`undo` takes trust away.** A revert puts the change class back to `shadow`. Only `undo --practised` counts as the practised revert that `auto` needs.
- **Only the forge layer marks a draft**, because each forge does it in its own way. An external forge gets the field `draft`.

## D16. The orchestrator's database lives for one run
Sortie counts sessions and retries in its database. A count that survives blocks an edited ticket, and no count at all made the factory ask a tracker 85,000 times when it refused to move a ticket. So each run gets a new database in `<data>/route-N/pass`, one session for each ticket and ten seconds between tries. Our ledger and audit log hold what must survive. Nothing in the old database is read again, so there is nothing to back up before a schema change in it.

A route in which no job works for five minutes ends with an error. Otherwise one ticket that the tracker lists but does not let the factory read would block the other routes.

## D17. One lock for each data folder and process
Planner, worker and reviewer each have a sandbox provider. They share the lock on the data folder, and a second process is refused. The lock uses `flock`, so the router runs on Linux and macOS and not on Windows.

## D18. What the attackers changed
Three fresh attackers played a hostile ticket author, a hostile repo, a hostile worker, a hostile approver and a hostile provider. 23 attacks worked, all on content, people and providers; 17 on the sandbox did not. `docs/factory/security` has each one with its answer. The answers that change how the factory behaves:
- **An approval names the text of the ticket**, not only the plan. A later edit needs a new approval, and whoever edited cannot approve on Jira, GitHub and GitLab.
- **Checks run on files without the git attributes of the change.** So git 2.41 or later is needed.
- **Trust belongs to engine, packs, harness and model.** Another writer starts at zero.
- **A private certificate authority counts for one server.**
- **`.gitattributes` is factory policy**, because it can hide a change from the person who reviews it.

Two limits stay, because no code can close them: Gitea and Linear do not say who edited a ticket, and a planner that reads two repos can carry words between them. The panel and `doctor` say so.

## D19. Finished work follows a changed route
The folder of a route is named after what the route connects. When that changes, a ticket looks for its finished work in folders that no route uses any more. It must share a repo with the new route. Wrong work cannot be delivered by this: the plan and the config are compared again, and the old commits only serve to recognise the branch.

A fourth attacker then broke seven more cases around crashes. One rule answers most of them: **a job that goes on after a crash answers the same questions as a new one**: policy, repos of the route, free place, CI. What it does not repeat is the work of the model.

## D20. The data folder has a layout number
The first run of a release with another layout copies the folder before it goes on, and an older release refuses a newer folder. There is no code that changes a folder back; the upgrade guide says which files to move.

## D21. Sortie's own pages stay, out of the way
Its README, policies, release files, install scripts and GitHub workflows are in `docs/sortie`, `scripts/sortie` and `.github/sortie-workflows`. In their old places, strangers would take them for ours, an install script would install another program, and GitHub would run workflows that post to somebody else's channels.

## D22. A release is signed with an SSH key
`ssh-keygen -Y` signs and checks a file, and everybody has it. The build gives the same bytes twice, so anybody can compare a release with the source. No signing service and no account are needed.

## D23. The web panel grew, and stayed plain
The panel shows the whole factory now, still from the audit log alone, so it cannot say anything that the log does not hold. Pages are HTML from the server. One script of our own loads a page again when the log grew; no framework, no build step, no font from elsewhere, so it works in a closed network and the content policy still forbids everything else. It never swaps the page on which somebody approves.

## D24. A job has one name
GitHub, GitLab and Gitea call a ticket by its number, and the factory names the job after project and number. Results, waiting plans and cost were stored under the number but looked up under the name. So an approved plan was not found again, and each run planned, and paid, anew. The tests did not see it, because their tickets had the same text for both. Now the name is taken once, at the start of the job.

## D25. What the join of the proof round kept
Several sessions fixed the same mistakes in their own way. Kept is one parser for flags behind `doctor`, `run` and `audit`, and one list of problems in `doctor`. An approved plan lives until the text of the ticket, the plan in it or the list of repos changes; labels and limits no longer end it. A plan replaces an older question only of the same ticket on the same server. The question to the policy after a job is recorded as `gate.follow_up`, so the panel does not show that job as running. `undo` refuses a request whose address names another repo, except when a forge is a program of the company.

## D26. A list of a forge is not the truth
GitLab's list of requests can show an old commit for minutes. The factory uses a list only to find a request, and then reads the request itself.

## D27. The source is public, and nothing else
The owner decided to publish the source at `github.com/itumor/proofmill`, with the whole history: it keeps the credit of Sortie's authors, and later merges from Sortie stay possible. The Go module has that path now, so `go install` cannot fetch Sortie by mistake. A release, its key and an image are a later decision.

## D28. The panel writes factory.yaml
A project can be set up in the panel, and `factory.yaml` stays the one place that holds it. A second store would have to be kept equal with the file. Before a save, the new text goes through the same checks as at the start, and everything besides the one project must be equal to before; a file for which that fails is changed by hand. The page can do less than the file: no level above `propose`, no program, no variable outside `PROOFMILL_`, no secret that another server, a model or a feature uses. Otherwise the right to set up a project would be the right to run commands and to read every secret.

A project may name its own place of the tickets (`from.path`), so that one connection serves many projects. `--local` lets one person in without a login server, by a link that works once: whoever reads that terminal can change the files anyway.

## D29. A job recovers by itself, with one number
A step that fails is tried again, because most failures of a first real job were chance: a busy server, a CI that broke once. Each project has one number, `recover`, and all steps of a job share it. A number for each step would allow many times as many paid runs, and nobody could say how many. `limits.repair_rounds` stays as the default for all routes, and is 3 now instead of 2.

- **Everything that is not known to be hopeless is tried again.** The other way round, each error text that nobody thought of would end a job. A wrong guess costs a few tries, and the spending limit still holds. A provider that knows better marks its error with `ports.Final`. A refused login is found in the text, because git and external programs give nothing else.
- **A secret in the change ends the job.** Before, the writer got a second try. A writer that had a secret once should be looked at by a person. A file outside the plan still goes back to the writer.
- **The same patch is not checked twice.** After a CI that failed by chance, the evidence for exactly these bytes on the same base counts again.
- **A restart goes on with a repair of the CI.** The finished work holds all that is needed. The policy and the route are asked again first, and the tries that were used before still count. If somebody else changed or closed the request, a person goes on.

## D30. Models and limits change while the factory runs
`factory.yaml` stays the place for models and limits, and the setup page writes them there with the rules of D28. A run reads the file again before each job, so the change counts from the next job. A job keeps the settings that it began with, because a limit that grows below a running job is no limit. A file that breaks during a run does not stop it: the run goes on with the last good values and says so. Projects and connections still count from the next run, because a run holds its orchestrator for each route.

In the chart `factory.yaml` is a read-only ConfigMap. There the panel keeps only the changed models and limits in `changes.yaml` in the data folder, and every command lays them over the file before the company file is merged, so that what a company file fixes stays the last word. Two other ways were left out: the right to write the ConfigMap would let a stolen panel change projects and commands, and `helm upgrade` would undo the change without a word. A second full copy of the settings would hide later changes of the file. The price is a second place, so the setup page and `doctor` name each value that comes from there, and one button goes back.

The chart gets the panel as an option that is off by default, with a login server and without an Ingress. It has the rights of the factory, because it can start a run.

Four limits can be `none`: jobs at the same time, open requests, and the money for a run and for a day. It is a word and not a high number or 0, because 0 US dollars already means that nothing may be spent, and a high number looks like a limit that somebody chose. The word also goes to the proxy and to external programs, and one that does not know it refuses the job instead of spending without a limit. Repair rounds have no `none`, because a change that can never pass would go round for ever. The size of a worker and of a check are limits too, with the fixed values from before as defaults. In a file that extends a company file they only go down like the others, because they decide what one project may take of a shared machine.

## D31. The factory closes a ticket itself, and only looks at the merge
Closing words in a request would leave the closing to the forge: it works on GitHub, GitLab and Gitea only, closes at the first of several merges, and lets the text of a model name any issue. So the router still breaks such words, and the factory closes exactly the ticket of the job through the API of the tracker, after every request is merged. One step asks the forge, for `run`, `after-merge`, the panel and autonomy alike, and writes a record only when something changed. The time of the last question is in `asked.json` beside the log, because an answer without news is no event.

The comment comes first and the status second. Then the comment is the mark of a call that was cut off, and a closed ticket without it was closed by a person. When it is not sure who touched a ticket, it stays open: one click closes it, and a ticket closed by mistake is seen by nobody. A merged revert opens it in "review" and not in "to do", or the factory would build the same change again.

## D32. A way to reach a model is a provider of `model_choice`
How a role reaches its model was already a provider of the feature `model_choice`. It got a name for people, one sentence, what it still needs, and a place for single roles (`model_choice.roles`), and no new concept beside it. A provider brings its own sandbox when it needs one, so one choice is enough. The setup page offers only what is built in or named in `factory.yaml`.

- **No login with a Claude subscription, and no field for its token.** Anthropic does not permit other products to offer that login or to send requests through it. The built-in way is an API key or a cloud provider. A person who opens a transcript does that with their own Claude Code.
- **An estimate counts for the limits.** Otherwise a way without a bill would have no limit at all. Every page and message says that it is an estimate.
- **The transcript is a second archive behind the files of the job.** Its place in the stream says what it is, so no file of a repo can pose as it. With a secret in it, it is thrown away as a whole and not blacked out, because nobody can be sure of what is left. No error of a transcript stops a job.
- **`open` starts in an empty folder and leaves out the permission mode of the sandbox.** A checkout would bring settings and hooks of the repo into a session with the rights of the person. A session that is there already is never touched.
- **The panel has no button for it.** `claude --desktop` needs a terminal and a login, and a page that starts programs would be one more way in.

## Auto mode is one switch over the others, and a stop is a file
`auto_mode` does not write the single switches. It lies over them, so turning it off gives back exactly what was there. It cannot raise a protected class, because the level of such a class is decided after it.

- **The page may let a factory merge now.** Before, it could not raise a level above `propose`. The reason was the right to run commands and to read secrets, and a merge level gives neither. So only `auto` and `auto_now` are allowed there, with a tick of their own in the review. Engines and programs stay in the file. While a project merges alone, the form of the project cannot point it at another repo, and a new project always starts with a person who merges.
- **A company file has to allow it.** Without `allow_auto_mode: true` in the base, a file that extends it cannot merge at once. Silence means no, because a company file from before this version could not know the question.
- **`run --watch` is one round after the other.** The orchestrator can poll without end, but it holds one project for each process and would start a failed ticket again at each poll. A round is the same code as `run`, with the same store that knows what is done. A ticket that comes during a round can join it, see [below](#new-tickets-join-a-round-that-is-under-way).
- **The stop is a file in the data folder,** read directly before each start and each merge. So it holds for every process that shares the folder and stays after a restart. A file that cannot be read counts as a stop. `stop` works with a broken `factory.yaml` and with a broken log, because that is when somebody needs it.
- **Turning off counts at once, turning on from the next job.** A merge asks the newest settings. When they cannot be read, nothing merges.
- **No service is installed.** The guide has examples for launchd and systemd. What starts with a machine is the choice of its owner.

## Merging at once asks again directly before the merge, and any doubt leaves it to a person
`auto_now` has no history to rely on, so each merge has to prove everything anew. The log gives what was judged. The forge and the tracker are asked again directly before the merge call, and that call names the commit.

- **A lock in the log puts the project back, not a change of `factory.yaml`.** The file can be read-only or belong to a company, and a map of levels for each class would be lost. The lock is a record, so it cannot be removed without a trace. It holds for all classes of the project. `auto` keeps its own rule for lost trust.
- **The lock is for repos on a server, and each failure has a name.** Projects can share a repo, and two servers can have one of the same name. An admin turns on only what is named. The name of the failure keeps a repeated look from undoing the admin, while another failure of the same job counts. A connection with a new name or a new address stays off.
- **The writers of a ticket, and whoever set a label that the project needs, need the right to write code.** The last label starts the work, so all of them count and the time of the last one. A label can come from somebody with the role triage only, and it starts work that ends on the main branch. Rights are read when the merge happens, so somebody who left the team does not count.
- **The text must be the one at the label.** GitHub and GitLab say when a text changed. Gitea does not, so there any event after the label counts as a change. Jira, Linear and files know no accounts of the forge, so they never merge at once.
- **Unmet rules of the forge stop the merge, also when the token could pass them.** GitHub merges for an admin whose rules are not met. The factory therefore reads `mergeable_state` and accepts only a clean one.
- **The second account is a setting of the connection,** because it is a credential of that forge. The panel does not show it, so it refuses to move the connection instead of sending the token along. It approves last, and everything is asked once more after it. Its approval does not count as one of a person.
- **One merge at a time in each repo.** Merges at level `auto` count too, and of the old ones only the last. The next one waits for the CI of the main branch, so a second change does not land on a broken first one. Without a CI on the main branch it waits ten minutes. The CI of the last one is asked for two hours more, because a slow job can fail late.
- **A minute of quiet after each new check.** A forge does not say which checks will still come. A branch protection with required checks does, and the guide asks for one.
- **No own key forbids the automatic plan approval.** `plan_approval` in the policy does that already, and it wins over every setting of a project.

## D33. The results are a view of the log, and the look after a merge only tells
Whether the factory works was a question that only the log could answer, by hand. `factory/results` computes the answer from the audit log, the settings and the time. It has no store of its own, because a second one would have to be kept equal with the log, and because old logs work this way at once.

- **One ticket, one result.** Attempts would count a job that was started five times as five failures. A ticket belongs to the days in which its first job began, so a later run does not move it. What the forge says about the requests counts more than the last run.
- **No guess.** The cause of a stop comes from the words of the log. A reason that no rule knows is "not known". When a worker ended without telling what it used and the highest price was booked, the page says that, and not "money" or "memory". The step that knew the exit code now keeps it beside the limit.
- **A count, and a percentage only from 20 tickets.** "50 %" of two tickets is no measurement.
- **A job that says nothing for six hours, or twice the time of a worker, was cut off.** Otherwise a killed factory would leave jobs that run for ever.
- **Without targets the checks of the merged commit are followed by the look that `run` and the panel do anyway.** So nobody needs a timer, and its lock keeps two processes from asking twice. The look that finds the merge does not ask for the checks; the next one does. A draft by itself, as with targets, would surprise people who never asked for a watch, so here a person presses the button.
- **Broken before is not broken by.** Before a job is called broken, the commit before the merge is asked too. That needs a clone, once and only after a failure. When its state cannot be read, the job is still called broken, and the page says that the state before is unknown.
- **Seven days, then nobody asks.** A forge that is away is asked again. One that refuses, or has no checks, gives "not checked" and never "good".
- **A broken result without targets takes no trust from the class.** Checks of a branch fail for many reasons. The trust ends when a person drafts the revert, as before.

## D34. The panel has a login with one password
A person who wants to come back tomorrow had neither the link of `--local` nor a login server. So the panel asks for a user name and a password when the policy file names no login server. There is one user, the admin, with the rights and the path of `--local`. More users, roles and a second factor are what a login server is for.

- **No default password.** The source is public, so a default would be known to everybody. The first start makes one, prints it once, and keeps a bcrypt hash in `panel-login.json`, mode 0600. Beside it stands a random key that signs the cookie of a known browser. It is not made from the password, or a stolen cookie would be a way to try passwords at home.
- **At least 12 characters, also for a password in the settings.** The panel does not start with a shorter one.
- **The policy file has the last word.** A login server in it ends the password login at once, also in a running panel. A panel that started with a login server has to start again before it takes a password, so that an edit of the policy file alone opens no second way in.
- **A session belongs to the password.** It carries a print of name and password, and each request compares it. The hash in the data folder is read each time, a password that the settings name every 30 seconds, because it may come from a command.
- **Wrong tries wait, and nobody is locked out.** Buckets in memory: 5 for each address and one more every 30 seconds, 20 for the whole panel and one more every 5 seconds. A lock would give every stranger the power to keep the admin out. Behind a proxy all visitors share an address, and `X-Forwarded-For` is what the caller writes, so a browser that logged in before has 10 tries of its own. What stays: during an attack without a pause a new browser may not get a turn, and the guide names three ways around it.
- **The log gets one record for a series of wrong tries,** when it is over or after ten minutes. It only grows, and anybody could fill it.
- **`stty` hides the password in the terminal.** Every system on which the factory runs has it, also the image, and no new module is needed.
- **The chart takes a password only from the Secret.** One that the panel makes would stand in the log of the pod.

## A merge conflict is solved like a new change on the newest base
The result of a merge is judged as one patch: everything that the request changes, on top of the newest base. So the rules for files, class, secrets and size, every check and the review need no second form, and a merge cannot bring in anything that a plan would not allow. Only the commit that goes to the forge has two parents.

- **Whose commits are on the branch is decided by one hash.** The last commit of the branch is the one that the factory pushed, or somebody else was there. Names and addresses in commits are not asked, because everybody can write them. The hash comes from git and not from the API, which can lag behind.
- **The writer gets the files in conflict and nothing else.** A writer with the whole repo would solve more than was asked. When a check fails on the result, the usual repair follows, with the files of the plan.
- **Longer conflict marks.** They have 23 characters or more: the first length that no line of the two commits has. So a line below a heading is no mark, and one that stays behind is always found.
- **What git calls no text goes to a person.** With `binary` or `-merge` in `.gitattributes` git keeps our side and leaves no mark. The writer would return that file, and the change of the base would be lost without a word. The factory does not override the attribute, because the repo says with it that lines of this file cannot be mixed, as in a lock file.
- **The target is read from the forge, twice.** Before the work and before the push. A person who moves a request to a release branch must not get the main branch with it.
- **Tries are stored before the step that they are for.** A writer that breaks, a check that refuses and a kill all use one up, or a new round would give them back.
- **A solution by git alone is a try too.** All checks and the CI run for it, which costs money and time. Otherwise a base that moves every hour would keep a job busy for ever.
- **A conflict that a person gets does not make the job fail.** The request is open and its change was proven, so the job stays `opened` with a reason. The factory leaves this conflict alone for good, or it would ask the writer again in each round.
- **What is kept is small.** A delivered job leaves one file with its plan, patch and commits, not the clone. The commits come from the forge when they are needed. The price: requests of an older version have no such file, and their conflicts stay with a person.
- **A new commit of the factory starts the merge decision anew.** What the level `shadow`, `auto` or `auto_now` decided, the checks it saw and what the forge refused counted for the old commit. A record about another commit than the newest one never counts, also when it reaches the log later. The same goes for another writer model: the request stays one request, and its decision starts anew.
- **A broken target branch gets one repeat and one ticket.** A check that fails now and then needs no job, and more than one ticket for the same commit would let a factory order work from itself without end. When the repair breaks the branch too, a person looks.
- **Only `run --watch` repairs the target branch.** It alone starts the job for the ticket. A single run and the panel would leave a ticket that nobody works on.
- **The ticket for a repair is an ordinary ticket.** It has a plan, tests, a review and a request, so a repair has no right that other work lacks.

## New tickets join a round that is under way
One job can take hours, and until now a ticket that came in the meantime waited for its end although places were free.

- **The orchestrator polls again, and no second one runs beside it.** So one place counts the jobs, keeps the order of the tickets and obeys the stop. The hook `Again` stands beside `First` in `internal/orchestrator/once.go`. It is nil by default, so plain `--once` and `run` without `--watch` still poll once.
- **A ticket that this round has seen does not start again in it.** The next round decides about it. Otherwise a ticket that fails at once would start at each look.
- **A ticket that waits for a place survives a list without it.** A tracker can miss a ticket once, and a person can take a label off and set it again. The ticket starts only from a list that has it. When a place is free and two lists in a row come without it, the round forgets it.
- **With several projects, new tickets join only while one of the first look is left.** Projects have their turns one after the other, and a busy one would keep the next waiting for ever. A single project keeps nobody waiting, so it takes new tickets as long as a job works.
- **No look while no job may start.** After a stop, after a change of the switches or without money for the day, a ticket would join only to be held back, and would then count as seen.
- **A second look at a folder of tickets only adds.** A ticket that is known stays as it was, also when its file changed or is gone, because its job may be at work.

## A dark project needs its settings, an admin and its numbers
`mode: dark` lets a project run without people. It is the largest right that the factory can have, so three things have to agree, and each one alone means that a person merges.

- **The word in the file does nothing by itself.** `config.Load` never sets `Route.Dark`. Only whoever has read the audit log can, so a new command that forgets to ask runs a project with a person and not without one.
- **The permission is a record in the log and not a setting.** Whoever may write `factory.yaml` need not be an admin, and a permission that ended must not come back with an old copy of the file. The record names the project by its connections, repos and labels, so another repo needs a new one.
- **Below a target is the end, not a pause.** A number that moves around its target would turn the dark on and off, and nobody would learn of it. A broken main branch stays a pause, because the factory can repair that and see that it did.
- **The fall goes to `propose`, also with `auto_mode: true` beside it.** Otherwise bad results would lead to auto mode, which merges as much and asks for less.
- **The protections stay after a fall.** They only hold work back. The breaker and failover belong to the whole factory, so one dark project turns them on for all.
- **A version that cannot check the conditions runs nothing dark.** `autonomy.OpenConditions` is the one place that asks, and its default says that nobody knows. The package of `dark check` sets it, so the command, the page and the switch give the same answer.
- **Not known is open.** A project with too few tickets has no numbers, and two projects with one name have numbers that nobody can tell apart. Both stay with a person.

## A second review can decide in place of a person
`who_decides` lets a model decide about a class that always waited for a person. It takes away the last look of a human at a dangerous change, so in every doubt the old rule counts.

- **The level stays `propose`.** `Level` never rises for a protected class, and the record of the request keeps `propose` with a block `second` beside it. An older version that reads the log, or a part of the program that does not know the block, leaves the request to a person.
- **Every place counts, not only the first.** `Detect` stops at the first hit, which is enough to call for a person. A yes needs all of them, so `Places` returns every one, and `Detect` reads the same list. A change with one place of a class that a person has is for a person as a whole.
- **A class without a place is for a person.** The plan can name a danger that no pattern finds. Then there is nothing to ask about, and a yes would say nothing. This holds for every class of `extra_protected_classes`, because only plans name them.
- **The code decides what a yes is, not the model.** One answer for each place, with its file and line, no harm, and a way back. The verdict of the model can only make it a no. A finding is a no whatever its weight.
- **The review does not see the other opinions.** Neither the first review nor the writer is in its folder, because a model tends to agree with what it reads.
- **The patch is kept, and not made again.** The gates store the bytes that were judged under their SHA-256. A new diff from the forge could differ in a way that nobody notices.
- **One question for each commit.** Asking until the answer is yes would make the review worth nothing. An error or a used up budget counts as asked. A person is always there.
- **The question comes last, and everything is read again after it.** A review costs money and takes minutes. In that time somebody can push or object.
- **A text for the reviewer is a no before any model sees it.** Fixed patterns find the plain ones. The score leaves them out, so that it measures the model itself.
- **A class that went wrong is locked in the log and not in the file.** An old copy of the file must not bring it back. The lock of the project ends by itself in auto mode when the main branch is green, and this one does not: green checks do not say that nothing was deleted.
- **`factory_policy` and `secrets` cannot be chosen.** The schema, the code that reads the file, the question for a merge and the page each refuse them.
