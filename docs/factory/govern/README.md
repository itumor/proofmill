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
| Results | [what became of the tickets](../learn/README.md#see-whether-the-factory-works): how many were merged and are still good, time, cost, and where the others stopped |
| Cost | today against the limit, a chart of 30 days, and the cost by model and by job |
| Log | the audit log, with the check of its chain |
| Setup | projects, connections, how models are reached, features, models and limits, without secrets. An admin changes all of them but the features here |
| Automation | the switches of a project for what the factory does without a person, from the setup page or the first page. An admin changes them here, see [Auto mode](../guides/auto-mode.md) |

An open page follows the log every five seconds. The Approvals page never changes by itself: it says
that there is news, so that no other plan slides under the button. Everything works without
JavaScript too, after a reload. A job whose run was stopped from outside shows as moving until the
next run takes it up. On the Cost page the chart shows 30 days and the tables count the whole log.

"Merge" shows what the forge said last about the request: open, with its checks, a conflict and
approvals; merged, when and by whom; or closed without a merge. The page of the job links each request,
says how old the answer is, and shows what happened to the ticket. The panel asks every five minutes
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
   the repos. **Try again after a failure** says how often a job may try again when a step fails, from 0 to 5: 0 turns
   it off, and empty means the default of the factory ([Recovery](../run/README.md#recovery)). Several
   projects can share one connection.
3. Read the review and save. The next run works with it; nothing has to start again, except when a
   variable is new.

**Check this project** on the setup page asks the tracker and the repos of one project, as
`proofmill doctor` does, and shows its problems in the same words. "Route 2" is the second entry of
`routes`. Problems of the whole factory stand there too, those of other projects do not. An operator or
an admin can press it. It changes nothing in the tracker or the forge, calls no model, and ends within a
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

### Set models, the way to reach them, and limits

**Setup, Change the models** sets for each role the program, the provider, the name of the model, the
address of the server and the **name** of the variable that holds the key. The page offers only the pairs
that work together, and never asks for a key. **Setup, Change the limits** sets the values of `limits`.
An empty field means the default, which the page shows.

**No limit** is a choice for the jobs at the same time, the open requests and both amounts of money. In the
file it is the word `none`, such as `usd_per_day: none`. The review says what you give up. Without both
amounts nothing in the factory stops the cost, so set a limit at the provider of the model. Repair rounds
always have a limit, because a change that can never pass would go round for ever. The same page sets the
CPUs, the memory and the minutes of a worker and of a check. They have no "no limit", because one job could
then take the whole machine.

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
| auto_now | the factory merges as soon as everything passes, without earning it first. Not in this version yet |

`auto_mode: true` in a route means `auto_now` for every class that is not protected, and turns on everything else
that the factory does without a person, see [Auto mode](../guides/auto-mode.md).

`auto` unlocks for one route and one class after 20 right predictions in a row and one practised
revert (`reverted --practised JOB`). `reverted JOB`, or the button in the panel, puts the class back.
Both need the role operator or admin, and the policy is asked: for an exercise like for a start, for a
real revert like for a cancel, so that a freeze of new work does not hide a wrong merge. `undo` and
`after-merge` ask for both: without the right to start they draft nothing, but the class is locked.
`undo` and the revert of a broken release do this too; `undo --practised JOB` is the planned exercise.

A prediction counts when the factory looked twice: once after the CI of the request passed, and once
after a person merged it. `autonomy`, a run, `after-merge` and the panel all look; `autonomy` prints only
what it did itself. Only `autonomy`, `run --watch` and the panel merge, and none of them while the factory is
[stopped](../guides/auto-mode.md#stop-it). A merge by the factory does not count. After a real revert the 20 start again, and
the exercise stays valid. The level in the config stays `auto`: `"auto_unlocked":false` in the output of
`autonomy` says that a person has to merge.

The factory never merges: a protected class, a file that is not a document or program text, a job
with several requests, a branch that somebody changed, a repo without CI, or a request without any
passed check besides the patch check. It finds protected changes by patterns. That is a help and
no proof: a deletion hidden in ordinary code is a matter for the review and the checks.

The panel looks at open requests every minute (`--every`). Without the panel, use
`run --watch`, or run `autonomy` from a timer.

## Audit log and cost

- `audit-export --from 1 --limit 1000` prints records and the position to go on from.
- `audit-otlp` sends finished runs as traces to `features.audit.otlp`, and an open panel does so by
  itself. No ticket text is sent. A run that was stopped from outside sends nothing.
- Each record holds the hash of the one before. `audit checkpoint` prints the last number and hash.
  Store them on another machine, and check later with `audit verify --seq N --hash H`: without that,
  somebody who can write the file can also cut its end or write all of it again.
- `usd_per_run` and `usd_per_day` (UTC) stop a running job. The model proxy counts the
  highest possible price before a call. A provider that names its cost only at the end, such as a
  planner of your own, can go over the limit with its last call, and with `parallel` jobs each of
  them can. A job over `usd_per_run` is tried three times, and then again only after a change of the
  ticket or the config. A model call without a price also stops it, because the limit cannot be
  checked, unless both limits are `none`.
- Dollars of a way that [says so](../run/README.md#how-models-are-reached) are an estimate. Each record of
  them has `estimated: true`, the pages say "estimate, not billed", and the limits count them all the same.
