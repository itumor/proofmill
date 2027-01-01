# Roles, approvals, autonomy, audit and cost

This describes the parts that Govern built.

## What is a security boundary

| Way in | Who are you? | Boundary |
|---|---|---|
| Web panel | the login at your OpenID Connect provider | yes: the role comes from the policy file, on every request |
| Web panel without a login server | a user name and a password | yes, for one person: whoever has the password is admin |
| Command line, `--role` | whatever the caller types | **no**: it only prevents mistakes |

Whoever has a shell as the user of the factory can read its secrets and write its files. So protect
that account, and give people the panel only. The command line has no command to approve a plan.

## Policy file

```yaml
# factory.yaml
features:
  gates: { on: true, policy: policy.yaml }
```

```yaml
# policy.yaml
version: 1                      # raise it with every change, or the file is refused
login:
  issuer: https://login.example.com
  client_id: proofmill
  client_secret: env:PROOFMILL_OIDC_SECRET   # leave it out for a public client
  claim: email                  # or sub
people:
  - { id: vera@example.com, role: viewer }
  - { id: otto@example.com, role: operator }
  - { id: anna@example.com, role: approver, also: [anna-in-the-tracker] }
  - { id: rita@example.com, also: [rita-in-the-tracker] }   # may ask for work, cannot log in
plan_approval: [dependency]     # classes whose plan waits for a person, or [all]
```

| Role | read | start, report a revert | approve | configure |
|---|---|---|---|---|
| viewer | yes | | | |
| operator | yes | yes | | |
| approver | yes | | yes | |
| admin | yes | yes | yes | yes |

- Nobody approves their own job, also not an admin. `also` connects the names of one person.
- Nobody can approve a job whose requester is not in the file.
- Only the classes in `plan_approval` wait. The plan of any other class is built without a question,
  also of a protected one. A person still merges it.
- The first answer to a plan is final. A changed ticket, plan or config needs a new answer, and only
  the newest question stays open.
- An approval ends when the policy file takes that right from the person before the job has started.
  Then the plan waits for somebody else.
- The question of a ticket that was closed in the tracker stays until somebody answers it.
- Each decision in the audit log names the version and hash of the policy.
- Once a policy file was in use, the factory refuses to run without one.

## Stop or drain the factory

Both keep new work from starting. A stop is for when something is wrong, a drain for when the program has to end for a moment,
such as for an update.

| | `proofmill stop` | `proofmill stop --now` | `proofmill drain` |
|---|---|---|---|
| Holds for | the factory, also after a restart | the same | the `run --watch` that works now |
| Running jobs | go on to their end, which can take hours | end at once, and the work of a running writer is lost | end after the step that they are in, and keep its work |
| The process of `run --watch` | goes on and waits | goes on and waits | exits with code 0 |
| To work again | `proofmill start` | `proofmill start` | only a new `run`, no `start` |
| In the log | `factory.stopped` | `factory.stopped` | `factory.draining` |

A drain needs the role that a stop needs: operator or admin. As for every command, `--role` prevents mistakes and is no boundary.

- **A step** is one planner, tester, writer or reviewer. No other one starts after the order, also not for another try, a repair of
  the CI or a merge conflict. The tests that follow a writer still run.
- **A job that only waits,** for a CI, for a forge that is away, for a model whose usage limit is reached or for the
  files of another job, ends too.
- **The job ends as `waiting`.** That is no failure and uses no try. The next run goes on after the finished step, see
  [After a drain](../run/README.md#after-a-drain).
- **The time limit** is 30 minutes. `proofmill drain --within 2h` sets another one. When it is over, the run ends in any case, still
  with code 0. The step that was cut off runs again in the next run. What the writers before it finished is stored already. A second order
  can only make the time shorter.
- **Without a running `run --watch`** the command says so, ends with an error and stores nothing.

A stop that holds already stays: after a drain of a stopped factory, the next run waits for `proofmill start`.

## Start one ticket again

`proofmill again KEY` and the button **Solve the conflict** on the page of a job let the factory solve a merge conflict that
waits for the person who has to merge the request, see
[Conflicts while a request waits for you](../run/README.md#conflicts-while-a-request-waits-for-you). They need the role that a
start needs: operator or admin. The log says who it was, in `conflict.asked`. It is no approval: the class of the change, the gate
and who may merge stay as they are. A stopped factory has to be started first.

## Web panel

**For you alone on one machine:** `proofmill panel --local`. It needs no login server and prints a link
that works once and makes you admin for eight hours. It listens on this machine only. Without a
`factory.yaml` it starts with [the page that writes one](#the-first-start).

**For one admin who comes back tomorrow:** `proofmill panel`. Without a login server in the policy file it
asks for [a user name and a password](#log-in-with-a-password).

**For a team:** name a login server in the policy file, so that everybody has a role of their own.

`panel` listens on `127.0.0.1:8470`. For other machines put a proxy with TLS in front and name its
address: `panel --listen 0.0.0.0:8470 --url https://factory.example.com`. Register `<url>/callback`
at the provider. `--url` ends after the host: the panel cannot stand under a path.

A login lasts eight hours. It ends earlier when the person logs out, when the panel starts again,
when the password changes, and
when the policy file names another provider or claim. A person who is taken out of the policy file is
refused on the next click.

**What it can do, and what is on:** the page Setup lists every feature in three groups, with the number of all entries
in the title. A setting of a project names the projects that have it on, also when auto mode or dark turned it on. An
entry that is off says what it does and links to the page Automation or to its guide. A part of a feature that is off is
off too. The [self-update](../guides/self-update.md) is set up outside the panel, so the list does not say whether it is
on. The list only shows and changes no setting.

**On Kubernetes** the chart starts the panel when you [ask for it](../run/README.md#self-host).

### Log in with a password

There is one user, `admin`, with the rights that `--local` gives. The rules of the policy file hold for them
too: when the file lists people, `admin` must be one of them to approve a plan, and nobody approves a job of their own.

**The first login.** The first start of `proofmill panel` makes a password and prints it once in the terminal.
There is no password that is the same for everybody, because this program is public. The data folder keeps
only a hash of it, in `panel-login.json`. Where a system collects what programs print, such as a cluster or
systemd, the password ends up there too: set another one, or name one in the settings.

**Change it.** This asks twice and does not show what you type:

```bash
proofmill --data ./data panel password
```

A script sends one line instead: `proofmill --data ./data panel password < file`. The password needs at least
12 characters and never stands in the command itself, where other users of the machine can read it.

**Or name it in the settings,** as every other secret, by a variable, a file or a command:

```yaml
panel:
  login: { user: admin, password: "env:PROOFMILL_PANEL_PASSWORD" }
```

Then you change it at that place, and `panel password` says so. A file or a command is read again within half a
minute. A variable needs a new start. A password that cannot be read, or that has fewer than 12 characters,
lets nobody in. When you take the setting away, the hash in the data folder counts again, so set a new password then.

**A new password or a new user name ends every open login** within a minute.

**Lost it?** Run `panel password` on the machine of the factory, or change it where the settings name it.
Nothing else is lost.

**Wrong tries** have to wait: after five from one address, or twenty in all, the next one takes some seconds.
They are never locked out for good. A browser that logged in before with this password has tries of its own, so
somebody who guesses does not stop you there. The log has a record for each login (`login`), for each new password
(`login.password`), and one for a series of wrong tries with their number (`login.refused`), at most every ten minutes.
It never holds what somebody typed.

**Go over to a login server:** name it in the policy file, with a higher `version`. The password stops at once,
also in a panel that runs, and the panel has to start again to use the server. To go back, take `login` out of the
policy file, raise `version` again and start the panel. `proofmill doctor` says which login counts.

**What it does not protect against:**

- Somebody who has the password. There is no second factor, no list of devices, and one name in the log for
  everybody who shares it. As admin they can also turn on [auto mode](../guides/auto-mode.md), and then changes
  reach the main branch without a person. Use a login server for more than one person.
- Somebody who can read the data folder, the settings or the memory of the panel. They can do more than log in.
- A connection without TLS. The panel refuses an address on other machines that is not `https://`, but it
  cannot see whether your proxy really uses TLS.
- An attacker who guesses without a pause while you use a new browser: behind a proxy both of you share one
  address and wait for the same tries. Use a browser that logged in before, block the attacker at the proxy, or
  start `proofmill panel --local --listen 127.0.0.1:8471` on the machine of the factory.

See the panel first with sample jobs, without a factory or a login: `make ui-demo`, then open
`http://127.0.0.1:8470`.

| Page | What it shows |
|---|---|
| Jobs | whether the factory runs, the buttons to stop and start it, what merged without a person, what waits for one, and what failed for good. Then every job on the line: Start, Plan, Approval, Build, Checks, Request, Merge. Where it is, where it stopped and why |
| a job | what the role that works does now, its plan, each attempt with its evidence, its requests and ticket after the merge, the cost of each model, how to [look at the work in Claude Code](../guides/open.md), and all records |
| Approvals | the ticket next to the plan, for those who may decide |
| Autonomy | how far each class of change is from merging alone |
| Results | [what became of the tickets](../learn/README.md#see-whether-the-factory-works): how many were merged and are still good, time, cost, and where the others stopped. An operator or an admin [judges a sample](../learn/README.md#judge-a-sample-after-the-merge) of what merged without a person here |
| Cost | today against the limit, [how much of the limits of Claude, Codex and the API keys is used](../run/README.md#how-much-of-a-limit-is-left), a chart of 30 days, and the cost by model and by job |
| Log | the audit log, with the check of its chain |
| Setup | projects, connections, how models are reached, features, models and limits, without secrets. An admin changes all of them but the features here |
| Automation | the switches of a project for what the factory does without a person, from the setup page or the first page. An admin changes them here, see [Auto mode](../guides/auto-mode.md) |

An open page follows the log every five seconds. The Approvals page never changes by itself: it says
that there is news, so that no other plan slides under the button. Everything works without
JavaScript too, after a reload. A job whose run was stopped from outside shows as moving until the
next run takes it up. On the Cost page the chart shows 30 days and the tables count the whole log.

"Merge" shows what the forge said last about the request: open, with its checks, a conflict and
approvals; merged, when and by whom; or closed without a merge. The page of the job links each request,
says how old the answer is, and shows what happened to the ticket. When the factory
[solves a conflict](../run/README.md#merge-conflicts), that page lists the files, each try and the end. The panel asks every five minutes
when it has the tokens of the forge, once for each request and never for a visitor. **Check now** asks
at once. It needs the right to start a job, and the log keeps the click as `panel.start` with the name
of the job. Without a token, or when the forge does not answer, the page says so and shows the last
known state. A level where the factory may merge is looked at every minute as before.

The first page begins with what needs a person now: at most five jobs that broke the target branch, wait
or stopped in the last 30 days, each with one next step. After a merge the page of a job says
[whether the target branch is still good](../learn/README.md#look-at-the-target-branch-after-a-merge).
When it is broken, **Draft a revert** opens a draft request that takes the change back. It needs the right
to start a job, and the log keeps the click as `panel.start`.

### The first start

`proofmill panel --local` in a folder without a `factory.yaml` opens one page. It asks for:

- **a connection:** GitHub, GitLab or Gitea, for the issues and for the code, and the **name** of the
  variable that holds the token
- **a project:** its name, its repo, the labels that a task needs, and the checks
- **a model:** where it runs, its name, and the **name** of the variable that holds its key

The page never asks for a token or a key. It shows the whole file before it writes it, and where. Then
the setup page takes over. Set the variables, start the panel again so that it knows them, and run
`proofmill doctor`.

- The project gets the level `propose`: a person merges every request. More than that comes afterwards, on
  the page [Automation](../guides/auto-mode.md).
- The one model plans and writes. The review by a second model is skipped until you give the role
  `reviewer` another model under **Setup, Change the models**.
- A Jira or Linear project needs a second connection. Add it on the setup page afterwards.
- A file that exists is never written over. When two people save at the same moment, one of them
  gets the file and the other one is told. A file with a mistake is not a missing file: the panel does
  not start, and `proofmill doctor` says what is wrong.
- With a login server the file must exist, because it names the policy file that says who may log in. A
  data folder in which a policy file was in use has no first start either.

The panel writes to the place that `--config` names, so look at the path on the page when you expected
to see your own settings.

### Set up projects

A project says where tasks come from, which checks run, and which repos the code goes to. It is one
entry of `routes` in `factory.yaml`, and the panel writes that file. So you can use the page, an editor,
or both. Only the lines of what you change are new, and the rest of the file stays as you wrote it. In a file
with an unusual form, such as a dash alone on its line, comments stay but blank lines and line breaks may move.

1. **Setup, Add a connection:** a tracker or a forge with its address and the **name** of the variable
   that holds the token, such as `PROOFMILL_GITHUB_TOKEN`. The panel never asks for the token itself.
2. **Setup, Add a project:** the tracker, the place of the tasks, the labels, the checks, the forge and
   the repos. **Try again after a failure** says how often a job may try again when a step or the CI fails, from 0 to 5: 0 turns
   it off, and empty means the default of the factory ([Recovery](../run/README.md#recovery)). Several
   projects can share one connection.
3. Read the review and save. The next run works with it; nothing has to start again, except when a
   variable is new.

When the repo of a new project has no test, the factory first opens one small request that adds one, and the
other tickets wait until a person merged it. `baseline_test: false` in `factory.yaml` turns that off; see
[The first test of a new project](#the-first-test-of-a-new-project).

**Check this project** on the setup page asks the tracker and the repos of one project, as
`proofmill doctor` does, and shows its problems in the same words. "Route 2" is the second entry of
`routes`. Problems of the whole factory stand there too, those of other projects do not. An operator or
an admin can press it. For a new project it also runs the test commands of the packs on the main branch, in
the sandbox, and says under "Good to know" which pack finds no test. It changes nothing in the tracker or the forge, calls no model, and ends within a
minute; when a server is silent, the page says so. Each person can run one check at a time, and the log keeps the
click as `panel.start`. The panel asks with its own variables and its own Docker or cluster, so a token
that only the shell of `run` has is missing here. A token that a server repeats is shown as `[token]`.

Each save is in the log as `config.changed`, and the file before it lies in `settings/` of the data
folder. To go back, copy it over `factory.yaml`.

What the page does not do, on purpose:

- **Set an engine or a program:** whoever may write a command there could run anything. Do that in the file.
- **Raise the level** in the form of the project. That is a step of its own, on the page
  [Automation](../guides/auto-mode.md), with its own review and an extra tick. A project above `propose` can
  only change its name in the form, or go down to a lower level, so that nobody points it at another repo
  while it merges alone. A new project always starts with a person who merges.
- **Send a secret somewhere else.** It takes only variables that start with `PROOFMILL_`, refuses the key
  of a model or of a feature, and refuses a token that another connection sends to another server.
  An admin can still move a connection with its token to a new address; the review says so and the log keeps it.
- **Change a project of the base.** In a file that `extends` another one, the page shows the projects of
  both. Those of the base say "from the base" and can only change there; the page Automation shows their
  switches and changes none. Those of your own file can change, and you can add and remove them, under [the rules for such a file](../../../examples/overlay-company/README.md):
  a repo of the base, for example, cannot get a second project. When the base changes while a page is open,
  that page is old and saves nothing.
- **Change connections of a file that `extends` another one,** or a private certificate (`ca_file`). Use
  the file.

### The first test of a new project

A check that finds no test is `skipped`, and a skipped check never lets a request merge by itself. So in a repo
without tests, a person has to look at every request. The factory solves that once, at the start:

1. **It looks.** Before the first ticket of a new project, it runs the test commands of each pack on the main
   branch of each repo, in the sandbox, and counts the tests that pass. A project is new as long as the log has
   neither such a count (`baseline.measured`) nor a merged request for the repo.
2. **It opens one request** for each pack that ends well and finds no test. The job is called
   `baseline_<repo>-<pack>` and adds only test files. A pack whose command fails gets none: that is another
   problem, and its check says so.
3. **A person merges it,** at every level of the project. The other tickets end as `waiting` until then, with
   the pack, the repo and the request in the reason. The run after the merge starts them.

| Question | Answer |
|---|---|
| Can the test be empty? | No. The check `baseline test` breaks the rest of the repo on purpose and runs the tests again. When they still pass, it is `failed` and the writer has to try again. When they end without the name of a failed test, for example because the file of the test cannot load the broken code, it is `skipped`, and the person who merges has to look at that. |
| What if I close the request? | The factory opens no second one, also not after a restart. The tickets wait on, and their reason names two ways out: add a test to the main branch yourself, or set `baseline_test: false`. |
| What if the factory cannot count, for example because the forge is silent? | The tickets start as if there were a test, `run` says what went wrong, and the next run looks again. |
| Which packs take part? | Those that say how a passed test looks (`passed`) and which files hold tests. A pack that checks other things, such as `terraform`, gets a line in `doctor` but no request. |
| Which projects do not take part? | Those at the level `observe`, those without a pack, and those whose tests come from an external provider. |
| Does `plan_approval` count here too? | Yes. The author of the ticket is `proofmill`, so somebody else in the policy file approves it. |

`proofmill doctor` and **Check this project** say the same before the first run. That is a note and no problem,
so `doctor` still ends with 0. With `--offline`, or when the tests do not end in time, the note says that it is not
known yet. To turn the step off for a project:

```yaml
routes:
  - baseline_test: false
```

### Set models, the way to reach them, and limits

**Setup, Change the models** sets for each role the program, the provider, the name of the model, the
address of the server and the **name** of the variable that holds the key. The page offers only the pairs
that work together, and never asks for a key. The name of the model is a choice from a list with one group
for each provider, which [comes from the provider](../run/README.md#models) when its key is set for the
panel. For a name that is missing there, choose **Another name** and type it. The page says when a model
needs a price in `model_choice.prices` before a job can use it. **Read the list again** asks the providers
at once and keeps what you typed.

**Setup, Change the limits** sets the values of `limits`. An empty field means the default, which the page
shows.

**No limit** is a choice for the jobs at the same time, the open requests and both amounts of money. In the
file it is the word `none`, such as `usd_per_day: none`. The review says what you give up. Without both
amounts nothing in the factory stops the cost, so set a limit at the provider of the model. Repair rounds
always have a limit, because a change that can never pass would go round for ever. The same page sets the
CPUs, the memory and the minutes of a worker and of a check. They have no "no limit", because one job could
then take the whole machine. The amount for each project and day has no such box either: it is off by
default, so an empty field means no limit.

**Setup, Change how models are reached** chooses the way for every role, and another one for a single role.
Each choice says what it is and [what it still needs](../run/README.md#how-models-are-reached). The page offers
what is built into the program and the programs that `factory.yaml` names in `model_choice.programs`; nobody
can name a new program here, because that would be the right to run commands.

A change counts from the next job, also in a run that is under way; nothing has to start again. A job that
has started keeps its models, its way and its limits to the end. Three things to know:

- **A mistake does not stop a run.** When `factory.yaml` breaks, or a new model has no key or no known price
  in the running program, the run goes on with the last good values. It says so in its output and in the log
  as `config.kept`. When it takes new values, the log has `config.used`.
- **A new variable** reaches a run only when that run starts with it.
- **An open request over a new, lower `open_requests`** stays. New jobs wait until there is room.

The rules are those of the projects: only an admin, a review first, `config.changed` in the log with the old
and the new values, and the file before the change in `settings/`. A key stays with its server: when the
provider or the address changes to another server, name another variable. In a file that `extends` a company
file, the limits only go down and the models of the company file stay. That is also so for `none`, and for a
limit that the company file does not name: its default is then the most. A company with big repos raises
`worker_memory_mb` in its own file.

**Where nobody can write `factory.yaml`,** as in the ConfigMap of the chart, the panel keeps the changed
values, also those of the page Automation, in `changes.yaml` in the data folder. Each command lays them over `factory.yaml`, under the same
rules, and the setup page and `doctor` name them. They win over the file, also after an update of the file.
**Go back to factory.yaml** on the setup page removes them, and so does removing `changes.yaml`.
When the two do not fit together any more, a new run does not start and says why; the panel still does, so
that you can go back there.

## Autonomy

| Level | What happens |
|---|---|
| observe | a plan, nothing else |
| propose | a person merges (default) |
| shadow | a person merges; the factory records what it would have done |
| auto | like shadow, until the class is unlocked; then the factory merges |
| auto_now | the factory merges as soon as everything passes, without earning it first, see [Merge at once](#merge-at-once) |

`auto_mode: true` in a route means `auto_now` for every class that is not protected, and turns on everything else
that the factory does without a person, see [Auto mode](../guides/auto-mode.md). `mode: dark` does the same while an
admin allows it and every condition is met, and means `propose` otherwise, see [Dark](../guides/dark.md).

`auto` unlocks for one route and one class after 20 right predictions in a row and one practised
revert (`reverted --practised JOB`). `reverted JOB`, or the button in the panel, puts the class back.
Both need the role operator or admin, and the policy is asked: for an exercise like for a start, for a
real revert like for a cancel, so that a freeze of new work does not hide a wrong merge. `undo` and
`after-merge` ask for both: without the right to start they draft nothing, but the class is locked.
**Wrong** for a [sample after the merge](../learn/README.md#judge-a-sample-after-the-merge) puts the class back too, and the
policy is asked like for a cancel. `undo` and the revert of a broken release do this too; `undo --practised JOB` is the planned exercise.

A prediction counts when the factory looked twice: once after the CI of the request passed, and once
after a person merged it. `autonomy`, a run, `after-merge` and the panel all look; `autonomy` prints only
what it did itself. Only `autonomy`, `run --watch` and the panel merge, and none of them while the factory is
[stopped](../guides/auto-mode.md#stop-it). A merge by the factory does not count. After a real revert the 20 start again, and
the exercise stays valid. The level in the config stays `auto`: `"auto_unlocked":false` in the output of
`autonomy` says that a person has to merge.

The factory never merges: a protected class, except where a [second review](#a-second-review-for-a-protected-class) decides, a file that is not a document or program text, a job
with several requests, a branch that somebody changed, a repo without CI, a request with a conflict or one for
which somebody asked for changes, or a request without any passed check besides the patch check. It finds protected changes by patterns. That is a help and
no proof: a deletion hidden in ordinary code is a matter for the review and the checks.

One change looks risky and is not, so it does not count as such: a file that ends in `.schema.json` and only gets whole
new settings that are off or empty when nobody sets them. A changed or removed line, a new value in a list, or a default
that turns something on waits for a person. So does every removal of a folder, also of a temporary one.

The panel looks at open requests every minute (`--every`). Without the panel, use
`run --watch`, or run `autonomy` from a timer.

### Merge at once

**The risk:** with `auto_now` nobody looks at a change before it is on the main branch. A mistake that neither
your checks nor the second model find goes there too, and so does everything that your CI releases from it. What a
ticket asks for is done, so whoever may write tickets and code in a repo can now change its main branch without
a second person. The level is off by default. Use it where a bad merge is cheap and quick to undo.

The factory merges only when all of this is true directly before the merge. In doubt it does not merge, and the
page of the job says why:

- The CI of the forge passed for exactly the commit that was judged, and no check is gone that was there before.
  After a new check the factory waits a minute, because a CI can start a job late.
- Every check of the factory passed, and a second model reviewed the change (`review_agent`). A check that was
  skipped does not count as passed, and the review alone is no check.
- There is no conflict, nobody asked for changes, and the request goes into the default branch. What a deleted account
  asked for stays, and so does a request on a GitLab that does not say what its reviewers want.
- The rules of the forge allow the merge. The factory never goes around a branch protection, also when its token could.
- The class of the plan and the files of the diff are both not protected, and no file is of an unknown kind. Or a
  [second review](#a-second-review-for-a-protected-class) decides about each such class, and it said yes.
- Everybody who wrote the ticket or set one of the labels that the project needs may write to the repo today, and its
  text is the one that stood there when the last of these labels was set. To change a ticket, change the text first,
  then take a label away and set it again.
- The last change that the factory merged in this repo, at `auto` too, passed the CI on the main branch, or no CI came
  in ten minutes.
- The switch is still on, nobody stopped the factory, and the policy allows it.

The merge call names the commit, so the forge refuses it when somebody pushes in the last moment. The forge can make the
factory wait, because it still looks for conflicts. After such a wait, also at `auto`, the factory reads the checks and
the reviews once more. When a check is red, running, new, gone or cannot be read, or the target branch is another one,
it does not merge in this look.

At `auto` and `auto_now`, three refusals of the forge for one commit end the tries, and a person merges. A forge that is
away, busy or too slow refuses nothing: the next look reads all of the above again and then tries again, until a day
after the first try without an answer. Then a person merges.

| Tickets from | Can they merge at once? |
|---|---|
| GitHub, GitLab | yes, when the code is on the same server |
| Gitea | yes, when tickets and code are in the same repo, and nothing happened to the ticket between the label and the first look of the factory. Gitea does not say who changed a text, so a comment in that time is enough to leave the merge to a person |
| Jira, Linear, files, a schedule, a webhook, your own provider | no, because nobody can say there who may write to the repo |

An own provider for the forge does not merge at once either.

**The plan** needs no person for a class that is not protected, or that a second review decides about, and the log says "approved automatically". A policy
file with `plan_approval` for the class wins: then a person approves the plan first. That is how a company forbids it.

**A second account** can give the approving review that a branch protection asks for:

```yaml
connections:
  code: { type: github, token: "env:PROOFMILL_GITHUB_TOKEN", approver: "env:PROOFMILL_APPROVER_TOKEN" }
```

It must be another account than the one that opens the requests, and it needs the right to write to the repo. It approves only
what the factory is about to merge. Know what that means: a rule "one approval" is then met by a
program, and the approval stays when something stops the merge in the last moment. Where a person has to look, leave `approver` out or ask for the review of a code owner.

**After a merge** the factory watches the CI of the main branch for two hours. When it fails, when `after-merge` finds a broken
release, when the change is taken back with `undo`, `reverted` or the button, or when a person judges a sample of it as wrong, the project goes back to
`propose` for every class, and so does every other project that writes to one of its repos. The config stays as it is.
In [auto mode](../guides/auto-mode.md) `run --watch` turns it on again by itself, when nothing but a broken main
branch had turned it off, and the checks of its newest commit have passed for ten minutes. A project outside auto mode that merges at once in the
same repo prevents that. Only the request that repairs the broken branch is merged while it is off. In every other case only an admin turns it on again, with the button on the page Automation or with:

```bash
proofmill --role admin merge-again acme/app
```

The button is for all repos of the project, the command only for the repo that it names. A project with several repos
needs one command for each. When two servers have a repo of this name, put the connection before it: `merge-again code:acme/app`.
A class that merged after a second review stays with a person after that, see below.
The same failure does not turn it off a second time, but another one of the same job does.

#### A second review for a protected class

`who_decides: { data_deletion: second_review }` in a route lets a model decide about a class that otherwise waits for a
person. [Let a second review decide](../guides/auto-mode.md#let-a-second-review-decide) says what it does and what the risk
is. Nothing of the list above gets weaker: the CI, the objections, the judged commit, the limits, the policy, the first review
and the origin of the ticket count as before, and all of them come before the question and once more after it.

| Step | Where | Record |
|---|---|---|
| The request opens. The factory keeps the judged patch below `second/` in the data folder of the project, with its SHA-256, until the request is merged or closed | `Opened` of the gates | `autonomy.opened` with `second`: the classes, the places and the hash |
| Everything else has passed | a look at the open requests | `autonomy.second_asked` |
| The model answered, or could not | the same look, which can take as long as two runs of a worker | `autonomy.second` with the verdict, each answer and the reason for a no |
| It merges | the same look, or the next one | `autonomy.merging` with the classes, the places and the answers |
| A merge went wrong | a broken main branch, a revert or a wrong sample | `autonomy.off`, `autonomy.revert` or `sample.judged`. From these records on a person decides about the class |
| An admin chooses it again | the page Automation or `second-again` | `autonomy.second_on` |

`second-again PROJECT CLASS` needs the role admin and works only when the settings still say `second_review`. It does not turn
merging at once on again, for that is [`merge-again`](#merge-at-once). The policy is asked for each class of the change, so a rule
against a class still holds the merge back. The cost is booked for the job and its project, and counts for `usd_per_run`, `usd_per_day` and
`usd_per_project_day`.

What the factory cannot see:

- A danger that no pattern finds. The second review is asked about the places that the patterns found, and only its own
  reading of the change can find another one.
- A revert that somebody makes by hand on the forge. Run `reverted JOB` then.
- A main branch that broke after a person merged something. Only merges of the factory are followed.
- Who made a ticket fit the filter (`query`) of a project, for example with a milestone. Only its labels are asked for.
- A check that starts more than a minute after the others, before the merge. A branch protection with required
  checks holds that back.
- On Gitea, a text that somebody changed before the label was set and who has lost the right to write since. Read
  the ticket before you set the label.

The log holds the whole story of each merge: `ticket.origin` (who wrote the text and when the label was set),
`autonomy.checks`, `autonomy.held` (why it waited), `autonomy.merging` with all reasons, `autonomy.main` (the CI
afterwards), `autonomy.off` and `autonomy.on`. A [dark](../guides/dark.md) project adds `dark.on` and `dark.off`.

**What waits, and why:** `autonomy --queue` prints the open requests of each repo in the order in which they were
opened, each with the reason why it waits, or `nothing waits`:

```bash
proofmill autonomy --queue
```

```text
acme/app on code
  1  app-12  request 31  waits: the CI is not finished
  2  app-15  request 32  waits: class "production_database" always needs a person: store/orders.go line 12
acme/docs on code
  nothing waits
```

It only reads the config and the audit log. It asks no forge, writes no record and merges nothing, so it also works
while the factory is stopped, and it shows what the last look at the forge found. Requests of a project at the
level `propose` are not in this list, because the log has no merge decision for them: `nothing waits` does not count
them. The flag does not change how the factory merges, and nothing compares the main branch with the one that the
judged commit was built on yet.

A request that waits because of the class of its change names the file and the line that a rule found. When the name,
the mode or the content of a file as a whole decided, it names only the file. A removed line has the number that it had
`of the old file`. For the text that git shows behind the `@@` of a hunk, it is the first line of the hunk. The text of
the line is never there, because it can hold a secret. The page of the job shows the same reason, also at the level
`propose` when the plan has a protected class, and `proofmill results` lists it. The log keeps the place as `place` in
`autonomy.opened`; a request from an older log shows only its class.


## Tickets that overlap

`proofmill overlap` lists the pairs of tickets that seem to describe the same change, so that a person can let one
job do the work:

```bash
proofmill overlap
```

```text
SHOP-1 SHOP-2  score 0.75  words: csv, export, invoices  files: billing/export.go
tickets/untitled.yaml refused, not compared: a ticket needs a title and an author
```

- **The command closes nothing.** It only reads the ticket files: it writes no file and no record, asks no tracker and
  needs no network. Merging or closing a duplicate stays with a person, and a score never changes a route, a plan or a job.
- It compares the files of every connection of type `file`, also between two folders. It does not read the tickets of
  Jira, GitHub, GitLab, Gitea or Linear yet. A file is never closed, so every ticket file counts as open.
- The score is the share of title words, or of plan files in the same repo, that both tickets have, whichever is higher.
  Small words such as `the` do not count. A pair is listed when the score is over 0.50, and there is no setting for it.
- The files come from the plan in the ticket, also from one in its text. A ticket without a plan is compared by its title only.
- A file that cannot be used, such as one without a title or with a key that exists twice, is named and not compared. The
  command still ends without an error.

## Audit log and cost

- `audit-export --from 1 --limit 1000` prints records and the position to go on from.
- `audit-otlp` sends finished runs as traces to `features.audit.otlp`, and an open panel does so by
  itself. No ticket text is sent. A run that was stopped from outside sends nothing.
- Each record holds the hash of the one before. `audit checkpoint` prints the last number and hash.
  Store them on another machine, and check later with `audit verify --seq N --hash H`: without that,
  somebody who can write the file can also cut its end or write all of it again.
- `usd_per_run` and `usd_per_day` (UTC) stop a running job. The model proxy counts the
  highest possible price before a call against the limit of the run, and it starts no call before the
  router has booked the earlier ones and says that the job may go on. Calls that are open at the same
  time as the one that reaches the limit still end. A provider that names its cost only at the end, such as a
  planner of your own, can go over the limit with its last call, and with `parallel` jobs each of
  them can. A job over `usd_per_run` is tried three times, and then again only after a change of the
  ticket or the config. A model call without a price also stops it, because the limit cannot be
  checked, unless all limits on money are `none`.
- `usd_per_project_day` (UTC) is a cap for the jobs of one project on one day, and its default is `none`.
  One amount holds for every project. A project that reaches it starts no new job until 00:00 UTC, a job
  of it that runs is stopped like one over `usd_per_day`, and the other projects go on. The refused job is
  recorded with the name of the cap. Each usage record names its `project`, and
  `proofmill results --project NAME` prints what the project used today. Records from before this cap
  existed have no project and do not count towards it, and neither do lesson replays, `proofmill replay` and
  `review-score`, which belong to no project. The cap goes with the name of the project: projects with the same name
  share it, and a new name starts at 0.
- Dollars of a way that [says so](../run/README.md#how-models-are-reached) are an estimate. Each record of
  them has `estimated: true`, the pages say "estimate, not billed", and the limits count them all the same.
