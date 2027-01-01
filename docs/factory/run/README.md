# Running jobs: scheduler, sandbox, models, self-host

This page covers features 3, 4, 13 and 14. All settings are in `factory.yaml`.

## Scheduler

The scheduler lets many jobs run at the same time (`limits.parallel`), with one writer for each area
of a repo. Two areas overlap when one path contains the other. A job whose area is taken waits.
A single Markdown file does not count, because nearly every change adds a line to the same changelog or guide.
When two requests change the same lines there, that is a [merge conflict](#merge-conflicts) like any other.
`features.scheduler.shared` names more files that nobody waits for, such as a settings file that nearly every
change extends: `shared: [settings.json, "api/*.go"]`. A `*` stays inside one folder. Jobs then work side by side
and conflict more often, so use it together with `resolve_conflicts: true`.
A job that only waits, for the CI of its request or for the files of another job, does not count for `limits.parallel`.
Another job may work in its place, so up to twice as many jobs can be under way. Before it works again, it waits for a free place.
When more tickets wait than `limits.parallel` allows, a free place is filled within ten seconds. With more than four
jobs it takes longer, 25 seconds for ten jobs and at most a minute, so that a forge with a limit of calls is not asked too often.

With `features.after_labels: { on: true }`, a ticket can wait for another one. It is off by default, and then such labels are ignored.
A ticket with the label `after:KEY` does not start, and costs no plan, until the ticket KEY is closed or one of its requests is merged.
Until then its state is `waiting` with the reason `waits for KEY`, which `proofmill results` shows. Every run asks again,
and `run --watch` does so [within a round](#when-a-waiting-ticket-is-asked-again) too.

- KEY is the name of the job, such as `KAN-12` on Jira or `acme-app-7` for issue 7 of `acme/app`, in upper or lower case. It must be a
  ticket of the same project, or a file in the same folder. The route does not have to take it.
- With several `after:` labels the ticket waits for all of them.
- A ticket that names itself, two tickets that name each other and a KEY that the tracker does not know end as `refused`, and the reason
  names the keys. The next run after you correct the label starts the ticket. A longer cycle is not found: its tickets wait until you take a label away.
- A merged request counts when it is in a repo of a route that reads from the same connection and writes to the same one as this route.
  A ticket file is never closed, so only a merged request ends that wait.
- An external intake cannot look up a ticket, so there a ticket with such a label is refused.
- The label only makes a ticket wait. It merges and closes nothing, it changes no lease, and finished work is delivered in any case.

Leases are in `leases.json` in the data folder. Each router holds a lock file while it lives, so after
a crash the same ticket takes its lease back at once, and other tickets wait at most one minute.

The ledger (`tickets/` in the data folder of a route) remembers three things:

- **Answers.** A ticket that was refused, or whose worker failed in three runs, is not tried again before
  the text of the ticket or the config changes. A label does not count. A forge or tracker that does not answer does not count as a try.
- **Finished work that has no request yet.** After a crash the next run delivers it, without a new run of
  the worker. When the ticket was edited meanwhile, the new text counts: the job runs again, and its
  commit follows the old one on the same branch. A ticket whose request is already open gets no second one.
  When a person has pushed to the branch, the push fails and the ticket waits for that person.
- **Used tries.** A job that is killed while its writer works goes on with them, see [After a restart](#after-a-restart).

It does not keep the half-done files of a writer that failed, because they can be wrong. When the job
[tries again](#recovery), the next writer starts with an empty result folder. Its feedback says as text which
steps the failed one reached last, eight at most, and that its files are gone. The steps come from a model, so they
are marked as untrusted, and one with a secret is withheld. The record `recover` in the audit log has the newest of
them as `last_step`. The page of the job shows it below **Attempts**, and `proofmill results --json` gives it for the job.
A writer that did not start, or that shows no steps, such as many external programs, leaves no such text.

On GitHub, GitLab and Gitea the new status label goes on before the old one comes off. After a crash between the
two a ticket keeps both. It counts as in review and is not taken again. The old label goes when the factory closes the ticket after the merge, or remove it by hand.

The branch of a ticket is named after its key. Two trackers whose tickets have the same key must therefore
not write to the same repo: the second ticket would be taken for the first one.

When `limits.open_requests` requests in the repos of a route wait for a merge (default 10), further tickets of
the route wait too, before they cost anything. The next run after a merge takes them. This also holds for work
that was finished before a crash.

Finished work whose request is not open yet is asked again after a restart: a policy that became stricter
counts, and a repo that is not in the route any more gets no request. The job then says what to do.

A run that still cannot read the CI of its request fails, after its tries or after [an hour without a forge](#a-forge-that-is-away), and the next run looks again. So the token needs the right
to read the CI of each repo that has one.

You can change the labels, the connections or the repos of a route at any time. Its data folder is named
after them, and a ticket that comes back finds its finished work in the folder of the old route, as long as
one repo is in both. The same holds for a ticket that you move to another route of the same tracker. If no repo is in both, the ticket starts from the beginning.
Only finished work comes along: a plan that waits for an approval is made and asked again, a refused or
failed ticket is tried again, and requests in a repo that the route no longer has do not count for `open_requests`.

One run at a time works with a data folder. A second one ends at once with an error. The lock and the
leases work on one machine, so do not share the data folder between machines.

`proofmill run` handles what waits and ends. `proofmill run --watch` does that again and again until somebody
stops it, see [Auto mode](../guides/auto-mode.md#keep-it-running). `proofmill stop` and `proofmill start` hold for both.
`proofmill drain` lets a `run --watch` end soon without losing work, see [Stop or drain the factory](../govern/README.md#stop-or-drain-the-factory).
While the factory is stopped, a run from a timer or a CronJob ends with an error that names who stopped it.

`features.scheduler.on: false` lets jobs run without leases.

### When a waiting ticket is asked again

With `proofmill run --watch`, a ticket that waits for another one is asked again in the same round, about once a minute, as long as another job
of its project works. So it starts a few minutes after the other ticket is merged, closed or stopped. This holds for the label
`after:KEY`, for [`hold_overlap`](#wait-instead-of-a-conflict) and for [`orchestrate`](#start-the-tickets-in-this-order).

- With more than five such tickets each one is asked less often, and at least about every five minutes, so that the tracker and the forge are not asked too often.
- A question takes no try and writes nothing into the log while the reason stays the same. It calls no model either, except once for a ticket
  whose text was not [compared](#relations-that-a-model-finds) yet, because no other ticket was open before.
- Between two questions the ticket has no place. It is only asked when a place is free, after the tickets that have not run yet.
- Tickets that only wait do not keep a round open. When no other job works, the round ends, and the next one asks all of them. A drain or a stop
  does not wait for them either.
- A ticket that waits for a person, was refused or failed is tried once in a round. So is one that waits for `limits.open_requests`.
- When projects take turns, a ticket is asked again only during the turn of its project. `proofmill run` without `--watch` asks each ticket once.

### Several projects side by side

With several `routes`, the projects take turns: while the jobs of one project work, the tickets of the next one wait. Switch
`side_by_side` on, and one factory works on all of them at the same time:

```yaml
features:
  scheduler: { on: true, side_by_side: true }
limits:
  parallel: 6          # the places of the whole factory
routes:
  - name: Shop
    from: { connection: gh, labels: [factory], path: acme/shop }
    to:   { connection: gh, repos: [acme/shop] }
    parallel: 2        # the most places for this project
  - name: Website
    from: { connection: gh, labels: [factory], path: acme/website }
    to:   { connection: gh, repos: [acme/website] }
```

It is off by default, and with one project it changes nothing. Neither `side_by_side` nor `parallel` in a route makes a finished ticket run again.

**How the places are shared**

- All projects together never have more jobs than `limits.parallel`, and a project never has more than its `routes[].parallel`. The solving of
  a merge conflict and the repair of the update of a bot take a place too. A job that only waits, such as for a CI, gives its place away until it goes on.
- A free place goes to the waiting project with the fewest jobs, and with the same number to the one that waits the longest. When
  only one project has work, it may use all places.
- A job is never ended to make room. When one project has all places and another one gets a ticket, the ticket waits until the next
  job ends. To keep a place free for the others, give the busy project a `parallel` below `limits.parallel`.
- When a round begins, one place is held back for each project until its first look at the tracker has ended.
- With `run --watch`, a project without work is looked at again as often as `--every` says while the others work. With many places and many projects,
  a look comes less often, up to once a minute, because all projects together ask the tracker.

**What stays one for the whole factory**

- **The budget of the day.** While jobs of several projects work or wait, each job counts with its whole `usd_per_run` until it ends. A job waits when
  that does not fit into `usd_per_day` any more. So near the end of the budget fewer jobs work than there are places, and with `usd_per_run: none` and
  a limit for the day, one job works at a time as long as two projects have work.
- **`open_requests`** counts the open requests of all projects together, each of them once. Without the switch, each project counts those of its own repos.
  With several projects, you may want a higher number.
- **The [breaker](../guides/auto-mode.md#breaker-for-the-whole-factory)** and its trial, the pause at a [usage limit](#a-usage-limit-of-a-model), `stop` and `drain`. A drain ends the jobs of every project after their
  step, and the next run goes on with each of them. `stop --now` ends all of them.

When the tracker of one project does not answer, only this project waits. It is looked at again after a pause that grows, and the others go on.
Two projects that list the same ticket do not work on it at the same time.

While `run --watch` works, the first page of the panel and `proofmill order` name each ticket that waits for a place, and which projects have them:

```text
Waits for a place now (Shop has 2, Website has 4):
  12 of Shop waits for a place: the project has all of its 2 (routes[].parallel)
  31 of Website waits for a place
```

A new number in `routes[].parallel` or `limits.parallel` counts from the next job on. A new project, another connection or another feature counts from the
next round. So that this round comes, the factory takes no new tickets after such a change, until those that it knows have ended.

### Two factories on one project

Two factories with a data folder each, such as one on each of two machines, can share one project. Set `reserve_tickets` in the route of **both** of them:

```yaml
routes:
  - name: Shop
    from: { connection: gh, labels: [factory], path: acme/shop }
    to:   { connection: gh, repos: [acme/shop] }
    reserve_tickets: true
```

It is off by default. A factory without it does not look at the reservations of the other one, so the setting helps only when both have it. Both need the same
first repo in `repos`, because the reservations are there. Turn it on while no request of the project is open: a request from before has no reservation.

**What happens**

- Before a job asks the memory, the planner or any model, it pushes a small empty commit to `refs/proofmill/tickets/KEY` in the first repo of the project. The commit
  holds only the key of the ticket and a random name of the factory. The server takes it only when nobody else was faster, and nothing is ever forced or deleted.
- The factory renews the reservation every 5 minutes, also between two rounds, during a pause and while a request is open. Directly before each push of a change, each new request and
  each merge it renews it once more. When that fails, for whatever reason, the step is not done.
- The other factory says that another factory has the ticket, looks again in each round, and does nothing else for it. Nobody has to do anything then.
- When the ticket is closed after the merge, when the request is closed, or when the job has ended for good without a request, the ticket is given back. So is one that no job has asked for during a whole day.
  After that, the other factory may take it: a ticket that one factory refused can be planned once more by the other one. Take the label away when you do not want that.

**When a factory dies**, the other one takes its tickets over after 30 minutes without a new commit, which is the time of six renewals. So a restart of the
server or a short loss of the network costs no ticket. It measures the time with its own clock, from its own first look, so the clocks of the two machines need not agree.

- When the old factory left an open request or a branch, the job of the new one stops before the planner, and the reason names what was left. Nobody here knows which checks that work passed, so
  a person merges the request, or closes it, removes the branch and starts the ticket again.
- When the old factory comes back, it finds that the ticket is lost. It pushes, opens and merges nothing for it, and the job uses no try.

**What the two do not share**

- The files of running jobs. Two tickets that change the same file can run at the same time, one in each factory, and the second request may get a conflict.
- The signal that the main branch is broken, the budget of the day, `open_requests`, the number of jobs, the lessons and the audit log. Each factory has its own, so together they can spend twice the limit.
- Reverts and lessons, which are no work on a reserved ticket.

**What to know**

- Never copy the data folder to a second machine. It holds the name of the factory in `reserve/name`, and two factories with one name take each other for themselves.
- A single `proofmill run` without `--watch` renews only while it runs. When the next run starts more than 30 minutes later, the other factory may have the tickets by then.
- The account of the factory needs the right to push to `refs/proofmill/tickets/`. When the server refuses that, the job fails with the reason of the server.
  It is tested with plain git servers. Whether GitHub and GitLab take a ref outside of `refs/heads/` with the rules of your organization has not been proven here, so try it with one ticket first.
- Changing the setting makes no finished, refused or failed ticket run again.

**See whether it works**

```bash
git ls-remote https://github.com/acme/shop 'refs/proofmill/tickets/*'     # one line for each ticket that was ever reserved
grep '"action":"reservation\.' data/audit.jsonl                            # what this factory knows
```

| Record | Meaning |
|---|---|
| `reservation.taken` | The server confirmed the ticket for this factory. |
| `reservation.refused` | Another factory has the ticket. It is written once for each other factory. |
| `reservation.taken_over` | The other factory gave no sign for the whole wait, so the ticket is ours now. |
| `reservation.lost` | The ticket was ours, and another factory has taken it over. |
| `reservation.given_back` | The ticket is free. |

To turn it off, remove the line in both factories, or stop one of them first. The refs stay, and do no harm. To remove them, use `git push --delete` by hand while no factory runs.

### Move a project into this factory

A project that has a factory of its own can move into this one. The two factories do not know of each other, so make sure that never both of them
have its route. Then no ticket is done twice:

1. In the old factory, take care of what is under way. Let its open requests be merged or closed, because only the factory that opened a request
   repairs it, merges it and closes its ticket.
2. End the old factory. `proofmill --data old/data drain` lets each job end after its step. Take away the service or the timer that would start it again, or
   run `proofmill --data old/data stop` as well.
3. Copy the entry of the project from the `routes` of the old `factory.yaml` into the new one, with its connections and the variables of their tokens. A
   connection with a name that the new file already has needs another name.
4. Compare `limits`, `models` and `features`: they count for all projects of a factory. Set `side_by_side: true`, and `parallel` in the route if the project needs a limit of its own.
5. Run `proofmill doctor` with the new file. Then let the factory begin its next round, or start it.

The tracker says what is left to do: a ticket with a request has the status for review, so the new factory does not take it. A ticket that still has the
status and the labels for new work starts from the beginning, also when the old factory had begun with it or had given it up. Take its label away first if you do not want that.
Before a job begins, it looks for an open request from the branch of its ticket, and a ticket that has one gets no second one.

Do not copy the data folder or parts of it. The audit log is a chain that cannot be joined with another one. Keep the old folder as long as you need its log:
the results, the costs and the trust that a project has earned for merging start anew in the new factory.

### Is it alive

`proofmill alive` ends with 0 when the factory gave a sign of life in the last 10 minutes, and with 1 and the reason
when it did not or when no run ever gave one. It reads only the data folder: `proofmill --data /data alive`. It needs no
`factory.yaml`, takes no lock and writes nothing.

- The sign is a time in `watch.json` in the data folder. The loop that starts jobs writes it, at most once a minute. So
  a loop that hangs gives none, while a long job that takes every place does not matter.
- With several projects [side by side](#several-projects-side-by-side), each has such a loop. When one of them gives no sign for 5 minutes, the whole factory gives none.
- After the last ticket a run can still wait for a merge conflict or the update of a bot. It then gives signs only while such a
  job writes to the log. The job may be silent for two hours, or for twice `worker_minutes` or `check_minutes` when that is
  longer. After that it counts as hanging, the signs end, and 10 minutes later the factory is not alive.
- A factory that a person stopped is alive. So is one that waits for tickets, that the breaker pauses, or that
  `run --watch` keeps waiting after a failed round.
- A tracker, forge or model that is down does not make the factory dead, because a new start would not help.
- A run without `--watch` leaves its last sign behind for the time until the next run. A run that fails at its start, because
  it cannot use the data folder or start the orchestrator, does not renew it. After 10 minutes of such runs the factory is not alive.
- `run --watch` takes its sign away when it ends. After a [drain](#after-a-drain) it leaves a last one, so the factory stays alive for the
  10 minutes in which the next run should begin. A long drain needs nothing special: the signs go on until the run ends.

Compose and the chart use the command as their [health check](#self-host).

### What waits

At its end `proofmill run` prints a waiting block. It has one line for each ticket that the log knows and that waits without
a request, the highest score first. The block only informs: it does not change the start order, and no ticket
gets past a lease or an area that another job holds.

The score is impact + urgency - risk - cost:

- **Impact** and **cost** are always 0 for now, because nothing stores them yet.
- **Urgency** is one point for each full day since the ticket began.
- **Risk** is the place of the risk class of the plan, from 1 for `docs` to 10 for `factory_policy`. A stricter class
  gives a lower score.

Tickets with equal scores keep the order in which they came. A ticket whose class is not known, such as one that has no plan
yet, is always last. With `--watch`, only a round that worked on a ticket prints the block.

### The order of the tickets

`proofmill order` shows which open tickets wait for each other and why, and which would start next. It only reads the
audit log and the settings: it writes nothing, asks no forge, tracker or model, and **changes no start**. The factory
starts jobs as described above, unless a project has [`orchestrate: true`](#start-the-tickets-in-this-order). Then the last
line names the projects whose jobs start in this order.

```bash
proofmill --data data order
```

```text
Would start next (4 of 4 places are free):
  a-app-1: needed by 1, files in its plan: 2
  a-app-4: needed by 0, files in its plan: 1
Waiting:
  a-app-2 waits for a-app-1: label after:a-app-1 (person)
  a-app-3 waits for a-app-1: both change page.html (files)
One after the other, in either order:
  a-app-2 and a-app-3: both change page.html (files)
This only informs. It changes no start.
```

Each reason ends with its source. There are three relations:

- **needs** comes from a person, with the label `after:KEY`. The command counts it also when `features.after_labels` is off. In
  this order only a merge of KEY ends it, or a KEY that [another merge solved](#a-ticket-that-another-merge-solved). That is stricter than the label today, which also lets a ticket start when KEY
  is closed. A KEY that is not in the log is named as unknown.
- **same place** comes from the files of the two plans, compared as in the [scheduler](#scheduler), with one difference:
  a file with code, such as `cli.go` or `page.html`, counts also when `features.scheduler.shared` names it. Data files on that
  list, such as `.json`, `.yaml`, `.toml` and `.txt`, and a single Markdown file hold nobody. It ends when the request of the other ticket is merged or closed, or when that
  ticket fails without a request.
- **same thing** comes from a person, with the label `same:KEY`. The younger of the two tickets waits until the older one is merged, closed or failed.

In a project with `orchestrate`, **needs** and **same thing** can also come from [a model](#relations-that-a-model-finds). Then the source is `model`, and the
reason has a quote from the ticket.

Of the tickets that wait for nothing, the one goes first that most others need, also through others, then the one with
fewer files in its plan, then the older one. A ticket goes before all of them when 5 others began to write while it was ready.
Two tickets with the same place never start together, and `limits.parallel` is the most that work at once. The limit
`open_requests` and the budget do not count here.

- Tickets whose labels form a circle wait for a person, and the line names all of them. The others go on.
- A plan that waits for its approval has no place yet, and holds no files.
- A ticket without a plan comes last, as `no plan yet`, because nobody knows its files.

`proofmill order --past` looks at the merge conflicts in the log and says how many of them this order would have avoided. A
conflict counts as avoided only when merged tickets explain it and the order would have kept each of them apart from the
ticket with the conflict. Each line says why, or that the log does not show the cause.

### Start the tickets in this order

`orchestrate: true` in a route lets a job start only when the order says that it may. It is off by default, and neither
`auto_mode` nor `mode: dark` turns it on.

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    orchestrate: true
```

To switch it off, write `orchestrate: false` or take the line away. Either way the change counts from the next run, or the next
round of `run --watch`, and a job that works goes on. Tickets that wait start then as without the switch, with the plan that they have.

A job makes its plan first, and gets it approved when the policy asks for that. Then, before it takes its lease and before any
writer runs, it asks the order. When another ticket goes first, it ends as `waiting` with a reason such as
`waits for acme-website-7: both change page.html (orchestrate)`. The first page of the panel shows it in the row of the job.
The job writes nothing and keeps its plan. It is [asked again](#when-a-waiting-ticket-is-asked-again) while other jobs work, and in every later round.

- **Tickets with the same place** run one after the other. The second one starts when the first one failed, or when its
  request is merged or closed. A failed job whose request is open still holds its files.
- **A ticket with `after:KEY`** waits for the merge of KEY, also when `features.after_labels` is off. When KEY failed, was closed
  or is not in the log, only a person can end the wait, so the job stands among those that need a person. Take the label away to start it.
- **Tickets that need each other or want the same thing** wait too, because [a model compares their texts](#relations-that-a-model-finds).
- **A new plan after a merge.** When a merge changed files of the plan since it was made, the job makes a new plan before it
  starts, which costs one more run of the planner. The new plan needs an approval like the first one. Markdown files count here too. A merge of other
  files keeps the plan, and so does a plan that stands in the ticket. Work that a [drain](#after-a-drain) left goes on with its plan.
- **No ticket holds others for ever.** One that could start and does not, for example because somebody took it out of the
  queue, goes first for 10 minutes. After that the others pass it.
- Finished work that has no request yet is delivered without this question.
- The order learns about a merge when the factory looks at its requests, so a ticket can start a few minutes after it.
- Jobs of a route without the switch start as before. The order sees them and lets others wait for them, but they wait for nobody.
  Switch it on for every route that writes to the same repo.
- It reads the audit log, so it does not work with `features.audit` off. The scheduler and its leases work as before.

**What it costs.** Fewer jobs work side by side. Tickets that change the same shared code file, such as the one with all
commands, run one after the other, and each waits until the request of the one before is merged or closed. So a request that
nobody reads holds all tickets behind it. Without the switch they run at the same time, and the later one may get a merge conflict.
The more tickets need the same file, the more places of `limits.parallel` stay empty. To lose less, split a code file that nearly every ticket
changes. Taking it off `features.scheduler.shared` does not help: the order counts it in any case, and the scheduler would then wait too.

### Relations that a model finds

In a route with `orchestrate: true`, the model of the planner (`features.plan.model`, or else the role `planner`) compares a ticket with
the other open tickets, right after its plan is made. It names two relations:

- **needs**: one of the two needs the result of the other one, whichever of them was planned first. It waits until the request of the other
  ticket is merged. One that already works is not stopped.
- **same thing**: both want the same. The younger ticket waits until the older one is merged or closed. After the merge the factory
  looks whether it is [solved already](#a-ticket-that-another-merge-solved).

Each relation comes with a quote, and the factory looks it up. When it does not stand word for word in the ticket that would wait,
the relation is dropped and holds nobody. The reason of the job shows the quote, such as
`waits for acme-website-7: needs it, the ticket says "Use the new login page" (orchestrate)`, and `proofmill order` shows it with the source `model`.

Such a wait ends after 24 hours at the latest, counted from the first time that the two tickets were named together. It also ends when the other
ticket failed or was closed. A relation that would close a circle does not count.

A label on the ticket that waits changes this at once. KEY is the key of the other ticket, as the reason shows it:

| Label | What it does |
|---|---|
| `after:KEY` | The ticket needs KEY, without a time limit. |
| `same:KEY` | The two want the same thing, without a time limit. The younger one waits until the older one is merged, closed or failed. |
| `free:KEY` | Removes what the model said about KEY. It does not remove `after:KEY` or `same:KEY`. |

Labels of a person go before the model. They count with `orchestrate`, also when `features.after_labels` is off. When you set one on the other ticket, it counts
from the next plan of that ticket.

- The model is asked once for each text of a ticket, so a ticket that waits costs nothing more. A changed text is compared again. The costs count for the job and its limits.
- It is not asked when no other ticket with a plan is open, when the role has no model, or for the updates of a bot and a first test. A ticket whose text seems to hold a secret is not compared.
- When the model fails or gives no usable answer, the log says so in the record `relations`, and the ticket goes on without a relation. It takes no try.
- Without the switch no model is asked.

### A ticket that another merge solved

When a ticket waited because of **same thing**, from the label `same:KEY` or from the model, and the request of the other ticket was merged since its plan
was made, its job first runs the acceptance checks of its own plan in the sandbox. Each check runs once on the newest commit of the target branch and once
on the commit before that merge. No model is asked, and no writer runs.

| What the checks say | What happens |
|---|---|
| every one passes now, and at least one failed before the merge | The ticket is closed. Its comment names the request and shows each check before and now. |
| one still fails | The ticket stays open and gets a new plan. A plan that stands in the ticket stays as it is. |
| every one passed before the merge too | That proves nothing, so the ticket stays open and the job goes on as usual. |

A check that passed before is listed in the comment as no proof. The job ends as `solved`, and `proofmill results` counts it as closed without a merge. The record
`solved` in the audit log holds the two commits, the request and each check. A ticket that waits with `after:` for the solved one can start then.

- The same plan is compared once with the same merges, also after a restart. When the tracker does not answer, the job fails, and the next run closes the ticket with the same proof.
- When you want more, open the ticket again and give it back its first status. The job then starts like any other.
- Nothing is closed when somebody changed, moved or closed the ticket, when `close_ticket: false` stands in the route, when the tickets are files, when a
  [drain](#after-a-drain) left work of the job, or when `features.tests.together` applies to a plan of several repos.
- The forge has to say how the request was merged. An external program that serves as the forge does not, and then the job goes on as usual. In a plan of
  several repos the other ticket needs a merged request in each of them.
- The approval of the plan comes first, so a plan that waits for a person is not compared yet.

## Recovery

When a step of a job fails, the job tries it again, up to three times. Set another number from 0 to 5 for a
project with `recover` in its route:

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    recover: 2
```

`0` turns it off. A route without `recover` takes `limits.repair_rounds`. In the panel it is
**Try again after a failure**, on the page of the project and on its page Automation. An empty field there leaves
`recover` out of the file.

In a file that extends another one, a route cannot have more tries than `limits.repair_rounds` of the base allows,
which is 3 when the base is silent.

All steps of a job share the one number, and every try counts towards `usd_per_run` and `usd_per_day`.

| What fails | What happens |
|---|---|
| Planner, writer or reviewer ends with an error, a sandbox does not start | The step runs again. |
| The model server, the tracker or the forge does not answer, breaks, or asks to slow down | The step runs again. |
| The forge does so when the requests are open, such as during the CI | The job waits and uses no try, see [A forge that is away](#a-forge-that-is-away). |
| The usage limit of a model is reached (status 429) | The job waits and uses no try, see [A usage limit of a model](#a-usage-limit-of-a-model). |
| A check, or a file outside the plan | The writer gets the output and repairs the change, without a pause. |
| The change adds something that looks like a secret | The writer gets the file, the line and the kind, never the value, and takes it out. |
| The same check refuses the change twice in a row | The planner makes a new plan, see [A new plan](#a-new-plan). |
| The plan holds something that looks like a secret | The planner makes a new plan before any writer starts, see [A secret in the plan](#a-secret-in-the-plan). |
| The planner says that no plan is possible | The job ends, see [No plan is possible](#no-plan-is-possible). |
| The writer makes the same refused patch again, and the project has `repeat_stop` | The job ends, see [Stop a repeated patch](#stop-a-repeated-patch). |
| The CI of the request | When the base branch has moved, the newest base is joined first, see [A red CI on an older base](#a-red-ci-on-an-older-base). The writer gets the log. When the patch stays the same, its checks and review are not repeated. The new commit starts the CI again. |
| The factory stops during a repair of the CI | The next run asks the policy again and goes on, with the tries that are left. |
| The factory is killed while the writer works | The next run goes on from the step `build`, with the tries that are left, see [After a restart](#after-a-restart). |
| A merge conflict of an open request, when the project allows it | See [Merge conflicts](#merge-conflicts). |

The pause before a try is 10 seconds, and it doubles each time.

**Never tried again:** a refusal by a gate, the policy or a person; a credential of the factory in the change; a refused login or
token; a wrong address, model name or command, and other mistakes in the settings; the spending limit. When
somebody else changed or closed a request while the factory was away, nobody repairs its CI.

A CI that failed once has to pass. When it gives no result for the repair within 30 minutes, the run ends as
`failed`, and the next run looks again.

Each try is a record `recover` in the audit log, with step, number, limit and cause, and with `last_step` when a writer failed. The panel shows "try 2 of 3"
and what failed. When no try is left, the reason of the job says so.

The number counts for one run of a job. A job that ends as `failed` may start again in a later run, as the
ledger above says. A repair of the CI and a merge conflict are the exceptions: their tries are stored with the
finished work. A run that was killed or stopped is one too, as the next part says.

### A forge that is away

When all requests of a job are open, it waits for a forge that does not answer, breaks (status 408 or 5xx) or asks to slow
down. It asks again about once a minute and uses no try, so a red CI after an outage still gets its repairs. With
`recover: 0` nothing waits, and the first error ends the run.

- Each wait ends after 60 minutes, which is no setting. The run then ends as `failed` and says that the forge was away. The finished
  work is kept with the tries that are left, and the next run goes on with it.
- An answer that says no, such as a missing right, a conflict or a push that is refused, does not wait. It counts as
  the table above says.
- The time of an outage, up to an hour, does not count for the 30 minutes that a job waits for its CI.
- While it waits, the page of the job says so, with the time at which the wait ends. The audit log has the records `forge.away`, with step,
  cause and end, and `forge.back`.
- Before the requests are open, a forge that is away costs tries like any other failure. The run ends soon, and the next one
  opens them.

### A usage limit of a model

When the model server answers with status 429, all jobs of the factory stop asking that model until the limit ends. The
time comes from `Retry-After` or from the reset headers of the provider. Without a usable time, the model is asked again
every 15 minutes.

- Waiting uses no try and writes no record `recover`. The job keeps its place and goes on at the same step. A writer starts anew, with an empty
  result folder.
- The wait is at least 10 seconds. What a run spent before the limit counts towards `usd_per_run` and `usd_per_day`.
- With `features.model_choice.failover` on and a further model set, the jobs use that one instead. After a 429 with a time the call goes to it
  at once. After one without a time the run ends, and the step runs again with the next model. A job waits only when every model of its chain has a limit.
- This works with the provider `builtin`. A limit that arrives only as text, such as from an external program, uses tries as before.
- The pause is in memory. After a restart the first call finds the limit again.
- A [drain](#after-a-drain) ends the wait, and the next run starts the same step without a new try.
- The panel does not show yet which model a job waits for. `proofmill results` shows a job that is silent for more than six hours as cut off,
  also when it only waits.

### After a restart

Before each run of the writer the job saves the tries that it used and its step in `step.json`, in the folder of
the ticket below `tickets/`. A restart goes on from the step `build`: the next run asks the policy again, takes the
stored plan and starts the writer. The restart itself uses no try, so after try 1 the next one is try 2.

- The half-done files and the model session of the killed writer are lost. The new writer has a new sandbox and an empty result folder.
- What the checks said about a change that was not finished is lost too, so a kill during them also goes back to `build`.
- When the ticket or the settings changed, the job has new tries.
- A run that ends by itself removes the file, so a job that `failed` has new tries in its next run. A run that only finds that the
  ticket still has to wait, such as for `limits.open_requests`, leaves the file as it is. Work that a drain left there has its own rule, see [After a drain](#after-a-drain).
- When `step.json` cannot be read, the job ends as `failed` before any writer starts, in every run. The reason names the file. Look at it, and
  remove it to start over with new tries.
- Once the work is finished, its `job.json` holds the tries, and a restart goes on with the request.

The record `resume` in the audit log has the step and the tries. `proofmill results` lists the job below **Went on after a restart**,
and `--json` has the step as `resumed` of the job.

### After a drain

[`proofmill drain`](../govern/README.md#stop-or-drain-the-factory) ends each job after the step that it is in. What a finished planner made is
stored anyway. For a finished writer, `step.json` has the step `checks`: the patch of each repo and the commit it belongs to, the checks that
passed since, and, when one refused the patch, what the next writer has to hear. The work of a finished writer is stored within a second or
two of the order, while the step that is running goes on, and again at the end of the job.

- The next run puts the patch on the newest base and goes on with the first check that is missing, or with the next writer.
- When the base has moved, every check runs again, also a review. When the patch does not fit there any more, the writer starts again.
  It still hears why its last patch was refused.
- A patch in which the factory finds a possible secret is not stored. The next writer only hears where it was.
  Tests of the tester that hold one are not stored either, and the tester writes them again.
- What the [tester](../judge/README.md#what-the-tester-sees) wrote is in `step.json` too, so nobody pays for it again. Its tests run on the
  finished change in the next run, also when every other check passed before the drain. The writer does not see them.
- [Hidden scenarios](../judge/README.md#scenarios) stay hidden from the next writer, and the saved patch does not delete them.
- A changed ticket, plan or setting makes another job, as above, and the saved work does not count for it.
- Checks that passed count only for the same build of `proofmill` and the same settings. After an update of the program they run again,
  also a review, but the writer does not. They run again too when the project begins or stops to ask for [the dark](../guides/dark.md),
  which turns checks on, and how the change merges follows the mode of the next run. When another model writes now, for example because
  the ticket has another label, the writer starts again, because no model may review its own work.
- When the next run fails or waits before it comes to the saved work, for example because the forge is away, the work stays for the run after
  it. Work that the run did take up is removed when the job ends.
- A plan that did not work stays thrown away, and the next planner hears why.
- `usd_per_run` begins at zero in the next run. `usd_per_day` and `usd_per_project_day` go on.
- A repair of the CI and a solved merge conflict are kept in the same way, next to the `job.json` of the finished work.
  When the base has moved, a kept repair goes on [together with the newest base](#a-red-ci-on-an-older-base). When that base is in conflict
  with the request, the repair is pushed on the old one, and the conflict comes after it. A repair that was made on a newer base and does
  not fit on the old one is thrown away then, and its try stays used.
- The look at the newest base before such a repair is no finished work: a drain during it gives the try back, and the next run looks again.
- `proofmill results` shows the job as one that the next run goes on with, and [the alarm](../guides/auto-mode.md#get-a-message-when-a-person-is-needed) calls nobody for it.

### A new plan

A plan can be the reason why no change gets through: it forgets a file, has a check that cannot pass, or
names a wrong risk class. When the same thing refuses the change twice in a row, the planner gets the
ticket, the old plan and the reasons, and makes a new one. The work for the old plan is thrown away.

- A job throws away two plans at most, and only while tries are left. With `recover` below 2 it never does.
- The new plan goes through the same approval as the first one. A stricter risk class waits for a person.
- A plan that a person wrote or approved is never replaced.
- Each new plan is a record `replan`, and the page of the job shows it.

### A secret in the plan

The request shows the plan, so a plan with something that looks like a password or a token is refused. The factory
looks for that directly after the planner, before the plan is stored or shown and before a writer starts.

- The planner makes one new plan. It reads the kind and the place, such as
  `password or token in the command of acceptance check 2`, and neither the value nor the old plan.
- It counts like every other new plan: for the limit of two, as a try of the job, and as a record `replan`.
- The job ends as `refused` with `refused: the ticket or plan contains a <kind>` when the new plan has the same problem, when
  a person wrote or approved the plan, when the ticket itself holds the text, or when no try is left.
- The value is in no reason and no record. The text of the request is searched once more before it is opened.

### No plan is possible

Sometimes no change in the repos can solve a ticket, for example because the code that it names is not there. The
built-in planner then answers with `{"no_plan": "the reason"}` in `plan.json` in place of a plan.

- The job ends at once as `refused` with `refused: no plan is possible: <reason>`. It uses no other try, and like every refused
  ticket it is not tried again before the text of the ticket or the config changes.
- The page of the job shows the reason, and the ticket gets one comment with it. Names, issue numbers and addresses in the
  comment do nothing. The status of the ticket stays as it is.
- When the reason holds something that looks like a secret, the page, the log and the comment only say that the text was withheld.
- When the tracker refuses the comment, the audit log has the record `comment.failed`, and the job ends in the same way. A ticket in
  a folder and an external intake get no comment.
- A missing, empty or malformed answer is no such answer, also `no_plan` without a reason or next to the fields of a plan. The planner
  is asked again.
- A ticket that is only unclear is no case for this. An external planner cannot give this answer.

### Stop a repeated patch

A writer that makes the same refused patch again gets no further, and each run costs money. `repeat_stop: true` in a
route ends such a job early. It is off by default, and `auto_mode` does not turn it on.

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    repeat_stop: true
```

After each refused patch the job compares it with its earlier refused ones in the same repo. When it made the same
one before, the writer does not run again and no new plan is made. The job ends as `failed` with a reason such as
`repeat_stop: try 2 made the same patch as try 1`, followed by what refused the patch. `proofmill results` shows it.
The record `repeat` in the audit log has the step, the repo, both tries and the hash of the patch (`patch_sha256`).

- A try is here one patch of the writer in that repo, counted from 1 and also over a new plan.
- Whitespace does not count, so a patch that differs only in spaces or blank lines is the same one. A repair that
  only changes the indentation, as in Python or YAML, therefore stops the job too.
- The stop does not change the ticket, the plan or the policy, and the ticket is not marked as refused. A changed
  ticket starts again, and an unchanged one may start again in a later run like any job that ended as `failed`.
- An open request is spared: when its CI is red or it has a conflict, the same patch may come again, because a CI can
  fail by chance.
- A patch that passes every check is never a repeat, and the number of tries stays the hard limit.
- Only patches of one run of the job are compared, and the output of the checks is not.

### A ticket that nobody wants any more

When somebody closes the ticket or takes its label while the job runs, the job ends and needs nobody. When a job
has stopped without a request, the factory asks GitHub, GitLab, Gitea, Jira or Linear for 30 days whether its
ticket is still open, as often as it [looks at merges](../learn/README.md#see-the-merge-and-close-the-ticket). Once the
ticket is closed, the job leaves the list of what needs a person (record `ticket.gone`). A job that stopped before it had a
plan is not asked for, and neither is an intake of your own.

## Branches that are left behind

When a person closes a request of the factory without a merge, its branch stays on the forge. This command lists
such branches:

```bash
proofmill cleanup
```

It deletes nothing, on the forge or anywhere else, and has no flag to do so. It also writes no audit record. Each
branch is one line with its repo and its request:

```text
candidate  acme/website  proofmill/acme-website-7  https://github.com/acme/website/pull/12
kept       acme/website  proofmill/acme-website-9  https://github.com/acme/website/pull/15  commit 1f0c2d3e4a5b is by somebody else
```

- **candidate**: every commit that is on the branch and not on the default branch is by the factory. Look at the
  request, and delete the branch on the forge yourself when nobody needs it.
- **kept**: the branch has a commit with another author or committer, or its commits could not be read. The reason
  is at the end of the line.

The names come from the audit log only, for changes and for [reverts](../learn/README.md), so a branch that the log
does not know is never in the list. Neither is a branch that is gone, or one with an open or a merged request, also
when a person opened that request. When a repo or a request cannot be read, the command prints the rest, names what
is missing and ends with an error. It needs the audit log of the factory, so name its folder with `--data`, and the
token of the project.

Sandboxes that a stopped factory left are not in the list, see [Self-host](#self-host).

## Merge conflicts

When the base branch moves on, an open request can get a conflict. The factory solves it when the project says so.
It is off by default. The switch is also on the page Automation of the panel.

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    resolve_conflicts: true
```

`keep_both` names files in which both sides are kept without a model, see [Keep both sides](#keep-both-sides).
`wait_with_conflicts` keeps the tries of a request that only waits for you, see
[Conflicts while a request waits for you](#conflicts-while-a-request-waits-for-you).

The factory looks while the job waits for the CI of its request, and at the open requests at the start and the
end of each run and every five minutes between. It solves one conflict at a time beside the tickets, and that takes
one of the places of `limits.parallel`. When it could not work on a conflict, the next run tries again.

1. The newest base comes into the branch of the request with a merge commit. The factory never rebases and never
   pushes with force.
2. Git tries alone. When it cannot, and [`keep_both`](#keep-both-sides) does not settle it, the writer gets the files in conflict and nothing else of the repo. An answer
   with a conflict mark, or without a file that both sides have, is refused. The marks have a length that no line of
   the repo has, so a line below a heading is never taken for one.
3. Every check and the review run on the result as on a new change: the whole change of the request on the
   newest base. It has to stay inside the files and the risk class of the plan. The review also knows
   [what was approved before](#what-was-approved-before).
4. Only then the merge commit is pushed, and the CI of the request has to pass again.

Each attempt to solve a conflict of the request is one try of the job, also when git solves it alone. The clean join
after [a red CI](#a-red-ci-on-an-older-base) uses no try and needs no switch. What the writer costs counts for
`usd_per_day` and for `usd_per_run` of that run. With `recover: 0` no conflict is solved. A try stays used when the
writer breaks, a check refuses the result or the factory is killed.

Turning the switch off counts at once, also for a job that waits for its CI. An attempt that has begun goes on to
its end. After `stop` no open request is taken up any more, and `stop --now` ends an attempt under way.

**A person goes on** when somebody else pushed to the branch or gave the request another target branch, no try is left,
the policy does not allow the plan any more, a file in conflict is no text, or the base moved files of the change to
another place. A file is also no text when `.gitattributes` says so with `binary`, `-merge` or `merge=binary`: git then
keeps one side without a mark, and the other one would be lost. The request stays as it
was, the job ends as `opened` with the reason, and the factory does not touch this conflict again.

The records are `conflict.found` with the files, `conflict.solved` with the merge commit and who solved it, and
`conflict.kept` with the reason. The page of the job shows them with each try. `review.note` says that a comment about
a finding was written on the request, that it waits and why, or that it was withheld because of a secret.

While the factory can still solve a conflict, the page Results says to wait for the next round. When the forge tells of
a conflict but the base has nothing new, no job starts.

It works for requests that were opened by a version with this feature. A conflict in an older request stays with a
person.

### Conflicts while a request waits for you

Each merge of another ticket can bring a new conflict into a request that is finished and only waits for a person. With
`wait_with_conflicts: true` such a conflict uses no try and starts no writer. It is off by default, and it only counts where
the project solves conflicts, with `resolve_conflicts` or `auto_mode`.

```yaml
    resolve_conflicts: true
    wait_with_conflicts: true
```

- **When it waits:** the request passed every check, and the gate said that a person has to merge it, because of its class
  or because of the level of the project. The factory notes the conflict with its files, once for each commit of the
  request and of the base branch. The page of the job and the list of what needs a person say "waits for you, with a
  merge conflict" and name the files.
- **When you decide:** press **Solve the conflict** on the page of the job, or run `proofmill again KEY`. Both need the right
  to start a job. A running `run --watch` takes it up in its next look at the open requests, and otherwise a run starts. A
  stopped factory stays stopped.
- **The try:** your decision uses a try when one is left. When none is left, it allows exactly one attempt more, and a
  restart gives no second one. When that attempt fails, a person goes on, as below. Without a conflict that waits, a start
  changes nothing.
- **After that** every check, the review and the CI run on the new state, and the request waits for you again. When the base
  moves on once more before the CI has ended, the new conflict waits too. Your start is no approval of the merge.

A request that the factory may merge itself, with the level `auto` or `auto_now` and a class that is not protected or has a second
review, solves its conflicts as above. So does one whose gate is an external program, because that does not say who merges,
and one that was opened before the setting was on, until its next conflict is solved. The setting counts from the next
round of `run --watch`. Once the CI of a request fails after a solved conflict, its repair uses the tries of the job as always.

The records are `conflict.waits` with the files and both commits, and `conflict.asked` with who decided.

### What was approved before

Solving a conflict does not reopen what the review had accepted. After a solved conflict the built-in reviewer gets, besides
the whole change, the change that was approved, the findings of that review, what is different now in the files of the
change, and the names of the files that were in conflict or that the base changed. It judges what is different, and what
the newest base means for the rest.

A serious finding (`blocker` or `major`) on a file that was not in conflict is asked once more. A second review, in a new
session of the same model, gets the ticket, the change and the finding as a claim. It does not learn who made the claim or
that the change was approved before, and it only answers whether the claim is right.

| Finding | What happens |
|---|---|
| on a file that was in conflict, or without a file name | it counts, as in any other review |
| on another file, and the second review agrees | it counts, and the log of the review says that a second review agreed |
| on another file, and the second review does not agree | it is minor and holds nothing back. The log says so, and the request gets a comment with it |

A file that the change does not touch is one that was not in conflict. A finding that counts goes to the writer as after
any other review: a normal round, with the whole repo on the newest base and all files of the plan. It takes a try.

The earlier approval counts only when all of this is true. Otherwise the review judges the change as a whole:

- the stored work of the request has a passed review;
- the text of the ticket and the plan are the same as then;
- each file that was not in conflict still has the same added and removed lines. Line numbers and the lines around them may
  differ. So a repair that changes such a file ends the approval too.

Tests, linters, the search for secrets, the protected classes, the CI and the rules for merging do not change. With
[`unverified`](../judge/README.md#findings-outside-the-diff) a finding outside the diff that the second review does not
share still leaves the decision to a person. An external reviewer (`exec:`) gets what it got before, and nobody asks it twice.

The approval comes from the stored work, so it also counts after a restart. A comment that the forge does not take waits
there too, and the factory tries again when it looks at the open requests. It never fails the job. gitleaks looks at the
comment first, and one with a secret is not sent.

### A red CI on an older base

A forge tests a request together with the newest base. When the CI of an open request fails and the base branch has
moved since, the factory first joins the newest base into the work, as above. The local checks run on the result
before the writer starts, and the writer gets their output together with the log of the CI. The repair is pushed as
a commit that has the old head and the newest base as parents, never with force.

- When git joins the two without a conflict, this uses no try beyond the one for the failed CI, and it needs no switch:
  it works without `resolve_conflicts` too.
- When there is a conflict, it is solved as described above if the project allows that. Otherwise the repair stays on the old
  base, as it does when the newest base moved files of the change or holds the change already.
- When the base branch has not moved, the writer repairs the change on the base that it has.

### Keep both sides

Two requests that each add a line to the changelog need no writer to get along. `keep_both` in a route names such
files. It is empty by default, and it only counts when the project solves conflicts, with `resolve_conflicts` or
`auto_mode`.

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    resolve_conflicts: true
    keep_both: [CHANGELOG.md]
```

The result has the lines that the newest base added and after them the lines of the request. Lines that both sides
added alike at the start of their blocks are there once, and so is a block that is the end of the other one. The record `conflict.solved` says `by: git`. The attempt is one try of the job, and every
check, the review and the CI run on the result, as for any other conflict.

The writer solves the conflict as before, with all its files, when:

- a file in conflict is not in the list, also when others are;
- one side changed or removed a line that was there before;
- a file is new on both sides, is gone on one side, or is no plain text;
- an added block at the end of a file has no line end.

Each entry is the exact path of a file from the root of the repo, such as `docs/CHANGELOG.md`, and not a pattern. An
absolute path or one that leads outside the repo, and another spelling such as `./CHANGELOG.md`, is refused when the
file is loaded. A change of the list makes no new work out of a finished ticket.

### Wait instead of a conflict

`hold_overlap: true` in a route keeps a second job away from a file that an open request already changes. It is
off by default, `auto_mode` does not turn it on, and it works with and without `resolve_conflicts`.

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to:   { connection: gh, repos: [acme/website] }
    hold_overlap: true
```

A lease ends with its job, but the request of that job stays open. With the switch on, a job looks at the open
requests of the factory once it has its plan and its lease, and before it writes. When the plan touches a file or
folder that a request of another ticket changes, the job ends as `waiting` with the address of that request, and
writes nothing. `proofmill results` shows the reason and says to merge or close the request. The job keeps its
plan, and the next run starts it once the request is merged or closed. `run --watch` does that
[in the same round](#when-a-waiting-ticket-is-asked-again) while another job works, and else in the next one.

- Files and folders overlap as in the [scheduler](#scheduler): a single Markdown file and the files in
  `features.scheduler.shared` hold nobody. This also counts when the scheduler is off.
- Two jobs at the same time are kept apart by the lease: a job gives it back only after its request is stored, so
  the second one sees that request. With the scheduler off there is no lease, and such a pair is not held.
- Only requests that the factory opened count. One that an older version opened has no list of files and holds nobody.
- Finished work whose request could not be opened is held in the same way before the next run delivers it. It is
  kept, and it is delivered without a new run of the writer once the other request is merged or closed.
- A job that already has a request of its own is not held, and neither is a repair of that request.
- Which of two changes is right is not decided here. That stays with the solver above and with a person.

## Sandbox

A worker is a container (`provider: docker`) or a pod (`provider: kubernetes`). It runs as user 65532
without capabilities, with a read-only system, without mounts of the host, and with limits for memory,
processor and time. `limits.worker_cpus`, `worker_memory_mb` and `worker_minutes` set them for the planner,
the writer and the reviewer (default 1 CPU, 1024 MB, ten minutes for each round), and `check_cpus` and
`check_memory_mb` for the checks (2 CPUs, 2048 MB, ten minutes, see `check_minutes`). `/work` and `/tmp` are in memory and
hold half of it each. When the system kills the worker of a big repo, raise `worker_memory_mb`. Docker or the
cluster needs that much for every job at the same time: a job uses up to one worker, or two checks side by
side, and a pod that finds no room waits until its time is over. Its only way out is a proxy of its own. Only the start
flag `--unsafe` allows you to switch the sandbox off.

`limits.worker_quiet_minutes` stops a worker that hangs before its whole time is over: one that prints nothing
to stderr for that many minutes. The reason of the job then starts with "the worker printed nothing for N
minutes", and `proofmill results` shows it as stalled. A new try counts as one of `repair_rounds`, as after any
failure. It is off by default (`0`), and a value from `worker_minutes` on has no effect. Only `docker` and
`kubernetes` apply it; a sandbox program of your own does not get it. Before you set it, look at one real run
and check that your harness prints its steps to stderr while it works. One that prints only at its end would be
stopped in the middle of its work.

When the router is killed, its Docker workers lose the model and the network at once, but the container
runs on until the next `proofmill run` removes it. In Kubernetes a pod also has its own time limit.

| Setting in `features.sandbox` | Meaning |
|---|---|
| `allow_hosts` | Names that a worker may reach: `host`, `*.host` or `host:port`. Default: none. |
| `private_ranges` | Private networks in which allowed names may be. Default: none. |
| `proxy_image` | The image of the factory. Default: `proofmill:latest`. |
| `network` | Docker: the network through which the proxy goes out. Default: `bridge`. |
| `runtime` | `default` or `gvisor`. |
| `namespace`, `context`, `kubeconfig`, `pull_secret` | Kubernetes only. Without `context` the current one of the kubeconfig counts, so name it. |

Docker needs version 28 or later. Kubernetes needs a network plugin that enforces network policies:
the first container of each worker tests this, and the worker does not start when the test fails.
Give the factory a namespace of its own: network policies add up, so another one that opens a way out for
the workers would weaken the sandbox. The factory looks for such a policy before each worker and refuses to
start. It does not see the policies of a network plugin's own kind, such as those of Cilium or Calico.

Kubernetes has no setting for the number of processes of one pod. Set `podPidsLimit` on the nodes.

An unknown word in this block stops the factory, so that a typo leaves no protection off.

These addresses are closed whatever the settings say: metadata services of the clouds, loopback and
link-local addresses, and IPv4 addresses hidden in IPv6 ones. In an IPv6-only network with NAT64 the workers therefore
reach no IPv4 host. The other addresses of the machine itself are closed unless `private_ranges` covers
them, so keep these ranges small.

The allow list sees names, not content. A worker can send data to every host on the list, so keep the
list short.

## Models

### How models are reached

A role reaches its model in one of the ways that `features.model_choice.provider` can name. The setup page
and `doctor` show the way in use and what it still needs.

```yaml
features:
  model_choice:
    on: true
    provider: builtin                      # for every role; this is the default
    roles: { reviewer: "exec:./our-gateway" }   # another one for one role
    programs: ["exec:./our-gateway"]       # programs that the setup page offers as well
```

| Way | What it is |
|---|---|
| `builtin` | Through the API, with a key: Proofmill holds the key in the model proxy, outside the sandbox, and the provider of the model bills the use. The rest of this chapter describes it |
| `exec:<command>` | a program of yours, see [How to add a provider](../../../factory/provider/guide.md). It says itself what it is called and what it needs |
| another name | a provider that somebody built into this program, see below |

The built-in way takes an API key, or the login of a cloud provider such as Bedrock or Vertex. It takes no
Claude subscription, because Anthropic does not permit other products to offer that login or to send their
requests through it ([Legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)).

A change counts from the next job, also in a run that is under way. A role that cannot work with a way is
refused with the reason: on the setup page before the change is saved, in `doctor`, and in the job.

**Dollars that nobody bills.** A way can say that its dollars are an estimate. Then the cost page, the
pages of the jobs and the messages of the limits say "estimate, not billed". The estimate counts for
`usd_per_run` and `usd_per_day` like a bill, so the limits still stop a job.

**A way of your own in Go.** Build the program with one more package that registers a provider of the port
`model_choice` and describes it. The name `claude` is not used here, so an extension can have it.

```go
func init() {
	ports.Register("model_choice", "ours", newModels) // image, command and name of the model for each role
	ports.Register("sandbox", "ours", newSandbox)     // only if the workers need one of their own
	ports.Describe("ours", ports.Way{
		Title:     "Through our gateway",
		About:     "One sentence for the setup page.",
		Estimated: true,               // its dollars are not billed
		Roles:     []string{"writer"}, // empty: every role
		Sandbox:   "ours",             // empty: the one of features.sandbox
		Needs:     func(e ports.Env) []string { return nil }, // what still has to happen, one sentence each
		Offers:    listModels,         // the models to choose from in the panel; nil: the providers are asked
	})
}
```

`Offers` returns a `[]ports.Offer`, each with a name and, when it is known, the thinking levels. The panel
shows at most 200 of them, waits 5 seconds and keeps the list for an hour. When it fails, the page shows the
models with a known price and not the error.

Leave `features.sandbox.provider` at `docker` or `kubernetes`: the roles of this way get its sandbox by
themselves, and the checks and all other roles keep the usual one. Such a sandbox can show
[what a role does](#what-a-role-does) with the package `factory/trace`:

```go
func (s sandbox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	seen := trace.Begin(ctx, r.Role)
	defer seen.End()
	seen.Hide(secret)              // a step or a transcript that holds it is thrown away
	cmd.Stderr = seen              // stream-json of Claude Code becomes steps; or call seen.Step("reads a.go")
	// ...
	seen.Keep(transcript)          // the JSON lines of one session; or seen.Drop("the reason")
}
```

The same lines carry the [limits of the subscription](#how-much-of-a-limit-is-left). A provider that learns
them in another way calls `seen.Limit`, or `quota.Save` with the data folder where it has no `seen`.

### How much of a limit is left

The page Cost shows how much of the limits of Claude, Codex and each API key is used, when each one starts
again, and when that was last seen. From 80 % of a limit of a subscription on, the first page says so.
`proofmill quota` prints the same, and `proofmill quota --json` is for a program.

The numbers are what a provider reported during a normal job. The factory makes no call for them and opens
no login of a person. What was not reported is called "not reported". Showing a limit changes nothing about
which job runs.

| Way to the model | What it reports |
|---|---|
| Claude Code with a subscription, through a provider of your own | the event `rate_limit_event` in `stream-json`: the window (5 hours, week, week for Opus or Sonnet, extra usage), when it starts again, and mostly only near the limit the share. Newer versions send the 5 hours and the week together, each with its share and its own time. The event comes when the state of a limit changes, so not in every job. A refusal without a share counts as 100 % |
| Codex with a subscription | nothing: the events of `codex exec --json` hold tokens and no limits |
| `builtin` with `anthropic` | the headers `anthropic-ratelimit-*` of each answer: requests and tokens, for each model. These are limits for a minute, never for a week |
| `builtin` with `openai` | the headers `x-ratelimit-*` of each answer: requests and tokens, for each model. OpenAI does not say in them how long the window is |
| `builtin` with `openai-compatible`, `bedrock` or `vertex` | headers with the same names, if the server sends them, and otherwise nothing |
| `exec:<command>` | what the program puts in [`provider_limits`](../../../factory/provider/guide.md) |

The newest report for each provider and window lies in `quota/` in the data folder. It holds the provider,
the model of an API key, the window, the share and the times, and no key, account or address. A report with
an impossible share or time is thrown away, and one that is older than a month is no longer shown. What runs
in a sandbox can forge its output, so these numbers are there to look at and not to decide with.

```go
seen.Limit(quota.Limit{Provider: quota.Claude, Window: quota.Week, Used: new(0.41), Reset: reset}) // Used is a share from 0 to 1
```

### What a role does

While a role works, the page of its job shows since when. With the harness `claude-code` it also shows the
last eight steps: which file the role reads or changes, which program it runs, and the start of what it
says. The arguments of a command and the content of a file are never shown. These words come from a model,
so they are cut short, searched for secrets and shown as plain text.

Afterwards the transcript of each role lies in `transcripts/<job>/<role>.jsonl` in the data folder, for
`limits.transcript_days` days (14). `0` keeps none and removes those that are there. What to do with it is
in [Look at a job in Claude Code](../guides/open.md).

- It comes out of the sandbox behind the files of the job, as one plain file of at most 16 MB, and only the
  user of the factory can read it.
- One that holds a secret is thrown away: by the patterns that also search a patch, and by the known tokens
  and keys of the factory. The log says `transcript.kept` with its hash, or `transcript.dropped` with the reason.
- A job that is stopped or runs out of time leaves none. A later round of the same role takes the place of
  the one before.
- Nothing in it changes the job, and the factory never runs it.

### A writer for a label

A label on the ticket can choose who writes. `features.model_choice.labels` maps a label to an entry of `models`,
which is called a profile here:

```yaml
models:
  writer: { harness: opencode, provider: anthropic, model: example-large, key: "env:PROOFMILL_MODEL_KEY" }
  docs: { harness: opencode, provider: anthropic, model: example-small, key: "env:PROOFMILL_MODEL_KEY" }
features:
  model_choice:
    on: true
    labels: { "skill:docs": docs }
```

| Labels of the ticket | Who writes |
|---|---|
| `skill:docs` | `models.docs` |
| none, or only labels that are not in the table | `models.writer` |
| two that select the same profile | that profile |
| two that select different profiles | nobody: the job ends as `refused`, and `results` names both labels |

- The profile writes the first change, every repair and the solution of a merge conflict. The planner and the
  reviewer stay the same. Without the table every job uses `writer`.
- The router reads the labels when the job starts, before the planner. Upper and lower case are the same.
  After a refusal, remove one label: the next run takes the ticket again. A new label alone does not
  start a ticket again that has a result.
- `proofmill doctor` names a label whose profile is not in `models`.
- A profile must not use the model of the reviewer. The review refuses to judge its own model, and `doctor`
  compares only `writer` with the reviewer, so such a job fails after the writer was paid.
- The table and the models that it selects belong to the trust of a route. When one of them changes,
  [autonomy](../govern/README.md) at the levels `shadow` and `auto` starts to count again.
- The transcript of a profile has its name: `proofmill open JOB --role docs`.
- A plan can propose a writer too, with the field `profile` and a name from `features.model_choice.profiles`. A
  label counts more than the plan, because a person set it. This table belongs to the trust of a route as well.
- The router does not check who set a label. Whoever may label a ticket, also a program with such a right,
  chooses among the profiles in the table, and nothing else.

### Through the API, with a key

`models.<role>` names harness, provider, model, address and key. The worker gets the address of the
model proxy and a word without meaning as key. The proxy adds the real key or signs the request,
allows only the configured model, counts tokens and cost, and refuses a call that could pass
`limits.usd_per_run`. It counts the worst case before each call, so a job may stop below its limit.
The limit belongs to one run of a job. After a crash or a stop the next run starts with a new limit.

The proxy passes on only the fields of a request that it knows. It refuses what costs extra or reaches
other hosts on the side of the provider: hosted tools, stored conversations, linked files, sound,
video, and documents other than their plain text. A request may have 8 MB, and a worker may have 8 calls
open at the same time.

| Provider | `key` | `url` |
|---|---|---|
| `anthropic` | API key | optional |
| `openai` | API key | optional |
| `openai-compatible` | API key, if the server wants one | the address with `/v1` |
| `bedrock` | `ACCESS:SECRET` or `ACCESS:SECRET:SESSION`, or a Bedrock API key | `https://bedrock-runtime.<region>.amazonaws.com` |
| `vertex` | service account JSON, or an access token | `https://.../v1/projects/<project>/locations/<region>` |

| Setting in `features.model_choice` | Meaning |
|---|---|
| `provider`, `roles`, `programs` | [How models are reached](#how-models-are-reached) |
| `labels` | [A writer for a label](#a-writer-for-a-label) |
| `images` | Image for each harness, for example `claude-code: registry.example.com/claude:1` |
| `prices` | USD per million tokens for each model: `input`, `output`, `cache_read`, `cache_write` |

A model of a paid provider without a known price is refused, because its limit could not work.

**Where the list of models comes from.** The page **Setup, Change the models** asks the provider with
`GET /v1/models`, for `anthropic`, `openai` and `openai-compatible`. It uses the saved address, or the
provider's own when none is set, and the saved key, when that is an `env:` variable that is set for the
process of the panel. What somebody only typed into the form is never asked. An answer counts for an hour,
a failure for a minute, and the button **Read the list again** asks at once. Without such a key, without a
usable answer in 5 seconds, and always for `bedrock` and `vertex`, the list shows the models with a known
price, and one line says why. A key in a `file:` or from an `exec:` command counts as no key here. When the
provider reports the thinking levels of a model, the list "Thinking" offers only those.

`make -C deploy harness` builds the images of OpenCode (MIT) and Codex (Apache-2.0). Claude Code has
commercial terms that each user accepts, so there is no recipe for it here: build your own image and
name it in `images`.

## Self-host

`make -C deploy image` builds the one image, which holds the router and the proxy.

- **One machine:** `docker compose -f deploy/compose.yaml --project-directory <folder> up -d`. The folder
  holds `factory.yaml` and `.env` with the `PROOFMILL_` variables. Set `features.sandbox.network` to
  `proofmill`. The factory gets the Docker socket, which is as strong as root on that machine.
  On Linux two things more: the factory runs as user 65532, so this user must be able to read the folder and its
  files, and `.env` needs `PROOFMILL_DOCKER_GID=<group>`, the number that `stat -c %g /var/run/docker.sock` prints.
  The panel is a container of its own, beside your TLS proxy in the network `proofmill`, where the proxy
  reaches it as `http://proofmill-panel:8470`:

  ```bash
  docker compose -f deploy/compose.yaml --project-directory <folder> run -d --name proofmill-panel --entrypoint proofmill factory --config /factory/factory.yaml --data /data panel --listen 0.0.0.0:8470 --url https://factory.example.com
  ```

  Its [password](../govern/README.md#log-in-with-a-password) comes from `.env` when `panel.login.password` in
  `factory.yaml` says `env:PROOFMILL_PANEL_PASSWORD`. To change it, change `.env`, remove the container and start
  it again. Without that setting `docker logs proofmill-panel` shows the password that the first start made,
  and `docker exec -it proofmill-panel proofmill --config /factory/factory.yaml --data /data panel password` sets
  another one.
- **Kubernetes:** `helm install factory deploy/helm/proofmill -f values.yaml`. Put the content of
  `factory.yaml` under `config`, and the variables in a Secret that `secretName` names. The service
  account can only start pods and network policies in its own namespace.

Both ask [`proofmill alive`](#is-it-alive) once a minute, and three bad answers in a row count. The first 10 minutes
after a start do not count, so that a new run can replace an old sign of life.

- **Compose** marks the container as `unhealthy` in `docker ps`. Docker Compose does not start such a container again by
  itself, so watch that state or restart it with a tool of your own. `PROOFMILL_POLL_SECONDS`, the pause between two runs, must
  stay well below 10 minutes (600), or a healthy factory looks dead between its runs. The panel container of the command above
  comes from the same service, so it shows the health of the factory and not its own.
- **Kubernetes** ends a run that hangs, and the next one of `schedule` starts. The pod of the panel has no such probe.

Both use `proofmill:latest`, the image that you built, until you name another one:

| | Name and version | What counts |
|---|---|---|
| Compose, in `.env` | `PROOFMILL_IMAGE=registry.example.com/proofmill:0.1.0` | The full name with its tag. It wins over `PROOFMILL_VERSION` |
| Compose, in `.env` | `PROOFMILL_VERSION=0.1.0` | Only the tag of the default image, here `proofmill:0.1.0` |
| Chart, in `values.yaml` | `image: registry.example.com/proofmill` and `version: "0.1.0"` | Both together. An `image` that already has a tag or a digest is used as it is |

The proxies of the sandboxes always run the same image as the factory. No image is published yet.

The chart refuses a token or key that is written into `config`, because a ConfigMap is no place for it. Put
words such as `no` and numbers such as `0123` in quotes, or Helm changes them.

The chart can also run the [panel](../govern/README.md), with the settings, the volume and the rights of the
factory. It is off by default and needs a login. For one admin that is
[a password](../govern/README.md#log-in-with-a-password) of your own, in the Secret that `secretName` names:

```yaml
secretName: factory # with the key PROOFMILL_PANEL_PASSWORD, at least 12 characters
panel: { enabled: true, url: "https://factory.example.com" }
config:
  panel: { login: { user: admin, password: "env:PROOFMILL_PANEL_PASSWORD" } }
```

To change it, change the Secret and run `kubectl rollout restart deployment/<release>-panel`. This ends all logins.
The chart does not start a panel that would make a password itself, because it would stand in the log of the pod.
That can only happen with a policy file that names no login server.

For a team it is a [policy file with a login server](../govern/README.md), here in a ConfigMap
`policy` with the key `policy.yaml`:

```yaml
panel: { enabled: true, url: "https://factory.example.com" }
volumes: [{ name: policy, configMap: { name: policy } }]
volumeMounts: [{ name: policy, mountPath: /policy, readOnly: true }]
config:
  features: { gates: { "on": true, policy: /policy/policy.yaml } }
```

This makes a Deployment and the Service `<release>-panel`, which only the cluster reaches. The Ingress with
TLS for `url` is yours to add. The panel and the runs share one volume, so they need one node unless the
storage class can do more. The panel cannot write the ConfigMap: changed models, ways and limits
[go to the volume](../govern/README.md#set-models-the-way-to-reach-them-and-limits), and projects are changed in the values.

The factory calls only the trackers, forges, models and hosts in `factory.yaml`.

**Undo:** `docker compose down` or `helm uninstall` stops the factory. The volume with the audit log and
the leases stays until you remove it yourself. [Stop it first](../guides/upgrade.md#commands-on-compose-and-helm)
and let a running job end: after `helm uninstall` the factory has no right any more to remove its pods.
Then remove what a stopped job left. These commands take the sandboxes of every factory on the machine or in the
namespace, so stop the others too:

```bash
docker ps -aq --filter label=proofmill.sandbox=1 | xargs docker rm -f
```

```bash
docker network ls -q --filter label=proofmill.sandbox=1 | xargs docker network rm
```

```bash
kubectl delete pod,networkpolicy -l proofmill.sandbox=1
```
