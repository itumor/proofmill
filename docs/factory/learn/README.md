# After the merge, memory and your own extensions

## See the merge and close the ticket

A person merges on the forge. The factory then asks the forge what became of each open request, writes
what changed into the audit log, and closes the ticket when the work is done. You need no setting for
it. It asks at the start and the end of `proofmill run`, every five minutes while a run works, in
`proofmill after-merge`, and every five minutes while the panel runs. So with neither a panel, a timer nor
[`run --watch`](../guides/auto-mode.md#keep-it-running), the ticket closes at the next run.

The ticket gets the status "done", one comment with links to the requests, and is closed. On GitHub,
GitLab and Gitea the labels for "to do" and "review" go away. This goes through the API of the tracker,
for this one ticket. Words like "Closes #7" in a request still do nothing.

When a run ends before it moved the ticket on, the ticket still has the label for "to do" at the merge.
On GitHub, GitLab and Gitea it is closed too, if the log says that the job took it with that label and no
later run of the job began. This waits until ten minutes after the end of the run. On Jira and Linear the
log holds no status, so there it counts as moved.

| The ticket stays as it is when | What happens next |
|---|---|
| a request of the job is still open | the next look asks again |
| a run of the job has begun and has no end in the log | the next look asks again |
| a request was closed without a merge | nothing. **Check now** in the panel asks again, for a request that was opened again |
| the plan names a repo that has no request | nothing |
| somebody changed its title or text, moved it, closed it, or opened it again after the merge | it is left alone for good; the log says why (`ticket.kept`) |
| somebody gave it to the factory again after the merge | the same |
| its address is not the one that the job was made for | the same |
| the tracker refuses | the job is not touched; the page of the job shows the reason, and the next look tries again (`ticket.failed`) |

### When only a part of the ticket is done

A plan that does only a part of its ticket says so in the field `remaining`, with what is left. The planner of
the factory writes it, and a person can write it [in a ticket](../connect/README.md#trackers). The request, the
page of the job and **Approvals** show it. When every request of such a plan is merged:

- the ticket stays open, with one comment that says what is done and what is left;
- on GitHub, GitLab and Gitea the labels for "to do" and "review" go away, so no job starts again by itself.
  On Jira and Linear a status is no label, so the ticket keeps its status;
- the log gets one record, `ticket.parted`, also when the factory stopped after the comment or the labels;
- the first page of the panel lists the job under "Partly done", with what is left, for 30 days.

Write a ticket of its own for what is left, and close the old one yourself. The label on the old ticket does not
help: its branch has a request already, and never gets a second one.

The table above holds here too, and with `close_ticket: false` the ticket gets no comment and keeps its labels. A
ticket that is left alone for good (`ticket.kept`) is not listed as partly done. When a revert of
the job is merged, nothing more happens to the ticket, because it is open. A plan without `remaining` does the whole
ticket, and the merge closes it.

### When the change is taken back

When a revert of the job is merged, the ticket opens again with a comment and the status "review", so
that a person looks at it. The factory does not start it again by itself. If only one of several
reverts is merged, it opens too.

Each closing is one record, `ticket.closed`, and each opening is one, `ticket.opened`. When the factory
stops between the comment and the record, the next look finds its own comment and writes no second one.

**Turn it off** for one project:

```yaml
routes:
  - from: { connection: gh, labels: [factory] }
    to: { connection: gh, repos: [acme/website] }
    close_ticket: false
```

The panel still shows the state of the merge then. To take back one closing, open the ticket by hand:
the factory does not close it a second time.

- **After an update** the first look also closes the tickets of older jobs whose requests are all merged,
  if the ticket is still in "review", or has the label of the start as above, and nobody changed it.
  Set `close_ticket: false` before the update if you do not want that.
- Without the audit log (`features.audit`) nothing is followed and no ticket is closed.
- `doctor` finds a status for "done" that the Jira project or the Linear team does not have. It does not
  see whether the workflow of Jira allows the step from "review" to it, or whether the token may write.
- Linear is not asked who opened a ticket again. There any other status than "review" counts as moved.
- Gitea does not say whether a draft has a conflict. The panel shows the conflict once the draft mark is gone.
- Tickets in files have nothing to close.
- A program of your own that serves as the forge has to answer `state` for all this. Without it `run` and
  `after-merge` print a line that starts with `requests:` and work as before.

## See whether the factory works

`proofmill results` and the page **Results** of the panel say what became of the tickets. Both read only
the audit log, so they need no network, and a log from an older version works too.

```
proofmill results                        the last 30 days, all projects
proofmill results --days 7 --project Shop   one project, and what it used today
proofmill results --json                 the same numbers for a program, with every ticket
proofmill results --target 0.05          also: did more than 5 % of the merged tickets break something?
proofmill results --by version           the numbers for each version of the factory: better or worse than before?
proofmill results compare a.json b.json  which of two versions of a workflow passes more tickets?
proofmill replay --with new.yaml ...     run past tickets with both versions, and write these two files
```

The report begins with five numbers that say how well the factory works alone. Each one is `n of m`:

| Number | What n and m are |
|---|---|
| a request at the first try | n: tickets that got a request and nothing had to be tried again. m: all tickets |
| merged without a person | n: tickets of which the factory merged every request. m: all merged tickets, also those that broke something or were reverted |
| checked after the merge | n: merged tickets for which the checks of the target branch gave a clear answer, good or broken, for every request. m: all merged tickets |
| still good 7 days after the merge | n: those with the result "merged and good" today. m: merged tickets whose last merge is at least 7 days old |
| judged samples that were wrong | n: samples in which a person found a mistake. m: all samples that a person judged, see [Judge a sample after the merge](#judge-a-sample-after-the-merge) |

- Who merged comes from the records `autonomy.merging`, `autonomy.merge_failed` and `autonomy.outcome`. A log
  without them, a merge that the forge refused, and a merge of another commit count as merged by a person.
- A merge that nobody checked, that broke something or that was reverted is not still good. A merge whose time
  the log does not know is left out of the last number.
- When m is 0, the line says `not measured yet`. Without any ticket the five lines are left out.
- In `--json` the first four are in `alone`, as `first_try`, `without_person`, `checked` and `still_good`, each with `n`
  and `of`. The last one is `sample`, with the same two fields. An `of` of 0 means that nothing was measured. The panel
  shows only the samples.

Every ticket counts once, in the days in which its first job began, and has exactly one result:

| Result | What it means |
|---|---|
| merged and good | every request is merged, and the checks of the merged commit passed on the target branch |
| merged and not checked | merged, and nobody knows more: the checks still run, there are none, they cannot be read, they failed before this merge too, or the check is switched off. The page of the job says which |
| merged and broke something | the checks of the merged commit failed, or a target of `after_merge` was broken |
| reverted | a request that takes the change back was merged, or a person reported it |
| waiting for a person | a plan to approve, or a request to merge |
| still running | a job works on it |
| closed without a merge | a person closed a request, or [another merge solved the ticket](../run/README.md#a-ticket-that-another-merge-solved) and the note says which one |
| stopped | the job ended without a request that somebody can merge, or the log ends in the middle of it |

These eight add up to all tickets. The other numbers:

| Number | What it means |
|---|---|
| got a request | tickets with at least one request, whatever happened to it later |
| how they got it | at the first try; after the writer repaired its change; after a step was tried again; after a stop, in a later run; or with checks that stayed red. A ticket for which several apply counts as a later run first, then as red checks, as a repair, and as a new try, so they add up too |
| from start to request | the median, from the first record of the ticket to the first request |
| from request to merge | the median. It measures people more than the factory |
| cost for each merged change | what the merged tickets cost, divided by their number. What failed is not in it |
| cost of what stopped or was closed | money without a merged change |
| used today | only with `--project`: the sum of the usage records of this day (UTC) that name the project, whenever its tickets began. `usd_per_project_day` counts the same records. In the JSON it is `today` |
| model calls of the last days | one line for each role and model: the calls and their cost in US dollars, see below |
| where the others stopped | the step, the cause, how often, the newest job, and one next step |

A cause belongs to one of four groups: the change was not good enough, the factory had trouble, a limit
was reached, or a person or a rule said no. A reason that the factory does not know is shown as not known.
A percentage appears from 20 tickets on. Dollars that are an estimate say so. "The highest possible price"
means that a worker did not say what it used, so the most that it could have used was counted.

A request that waits for a person because of the class of its change is in a list of its own, with the file and the line
that a rule found, such as `class "data_deletion" always needs a person: factory/x.go line 12`. The list names at most
ten. In `--json` each ticket has all of its own in `by_class`, with `request` and `reason`, and its next step says the
same. A log from an older version does not know the place, so its requests are not in the list.


`--target <share>` compares the merged tickets of the period with a share that you choose, from 0 to 1. It adds
one line at the end, such as `Broken after the merge: 3 of 20 (15.00 %), over the target of 10 %.`

- Broken are the tickets with the result "merged and broke something" or "reverted". All merged tickets count
  as the whole, also those that nobody checked, and the line says how many these are.
- A ticket whose checks failed after the merge and passed later, by a rerun or a repair, has the result "merged
  and good", or "merged and not checked" when another repo of it has no answer. It does not count as broken, and the line says how many of these there are.
- Below 20 merged tickets the line says "not enough data" and gives no verdict. The same holds for a period
  without tickets.
- It only informs. It stops nothing, changes no setting, and the command ends without an error when the share is
  over the target. In the JSON, the same answer is `broken_target`.

The lines for each role and model, such as `writer, claude-sonnet-5-5   12 calls, 3.40 US dollars`, are in
`proofmill results` and in the list `roles` of `--json`, and not in the panel.

- A call is one usage record of the log. It counts by its own time, also when its ticket began before the
  period. So these lines can add up to more or less than "cost of all these tickets".
- A call whose price nobody knows is never shown as 0.00. A line with only such calls says "no price", and
  another line shows the known sum and how many calls have no price. In the JSON, `no_price` is that number,
  and `usd` is without them.
- The role `rest` is what a worker reported only at its end. The log names no model for it, so the line says
  "model not known".
- They only show what was spent. No route, limit or stop uses them, and they do not say how good a model is.

**What the numbers do not prove.** They count the work of the factory. "Good" says that your checks passed
after the merge, and no more: a mistake that no check finds counts as good. They do not say whether the
ticket was worth it, how long a person read, or whether a person would have been faster. A project whose
settings changed can lose its older tickets to "unknown project".

`run` ends with the same words on standard error: what became of its tickets, and what needs a person now.
The JSON lines on standard output are as before. The first page of the panel names the same jobs.

### Judge a sample after the merge

Nobody reads a change that merged without a person. So the factory picks about one in ten of them for a look
afterwards, and the share of wrong ones tells how good the others are.

- A hash of the name of the job decides, so the pick is always the same and nobody can choose. Only a job counts
  of which the factory merged every request. One that broke something or was reverted since stays in the sample.
- The pick is written after the merge, as the record `sample.picked`, and no merge waits for it. The first look after
  an update also picks from the older jobs in the log.
- The page **Results** lists the samples that wait, the newest first and at most ten at a time, however old they are.
  An operator or an admin reads the change and presses **Right**, or chooses a kind of mistake and presses **Wrong**.
  Others see the list without the buttons.
- Each job gets one answer, which stays. The log keeps it as `sample.judged`, with `answer`, `kind` and who gave it.
- **Wrong** takes the trust of the class back [like `reverted`](../govern/README.md#autonomy): it does not merge
  without a person any more, and a project that merges at once goes back to `propose`. It takes no change back, and
  the ticket keeps its result. **Right** gives no trust.

| Kind in the log | What the page says |
|---|---|
| `wrong_result` | it does something wrong |
| `incomplete` | a part of the ticket is missing |
| `too_much` | it changes more than the ticket asked for |
| `broke_other` | it broke something that worked before |
| `security` | it opens a security hole |
| `weak_test` | its tests prove nothing |
| `other` | another mistake |

`proofmill results` and the page show a line such as `1 of 4`: of four judged samples one was wrong. Like the other
numbers it counts tickets that began in the chosen days. Samples without an answer are not in it, and without any answer the
line says that nothing is measured yet. In `--json` a picked ticket has `sample`, which is empty until somebody judged it.

## Try a change of the factory before you keep it

Three commands say in numbers whether a change of the factory itself does better. None of them changes a setting or a
prompt. The decision is a person's, in a normal review.

### Measure a new review prompt: `review-score --prompt`

`review-score` asks the reviewer about 20 changes, 10 of them with a planted defect
([Measure a reviewer](../judge/README.md#measure-a-reviewer)). With `--prompt FILE` it does so with your text in
place of the built-in [review.md](../../../factory/checks/review.md), for this run only. **Each run costs money.**

1. Measure the built-in prompt with `make review-score`, as that guide says. This also builds the program and the images.
2. Copy `factory/checks/review.md`, change the copy, and measure it in the same way:

```bash
PROOFMILL_IMAGE=proofmill:review-score bin/proofmill --config e2e/judge/reviewer.yaml --data bin/review-score review-score e2e/judge/testdata/review --prompt my-review.md
```

3. Compare the last line of both runs, `found N of 10 defects, N false alarms on 10 clean changes`.

- The line `prompt: sha256 ...` ties the numbers to the text. It is what `shasum -a 256 my-review.md` prints. Without `--prompt` the line is missing, and the output is as before.
- The command fails below 8 found defects or above 2 false alarms, with every prompt. It does not know what the built-in one reached: when that found 10, a new one with 8 is worse and still passes.
- An empty file is refused before the first question.
- The cost is booked and limited as without the flag. Use the same model for both runs. One run of 20 cases can be luck, so repeat it before you trust a small difference.
- Keep the part of the prompt that describes the answer. Without it the cases end with "no usable answer".
- To keep a prompt, change `review.md` in a request, with both results in its text.

### Run past tickets with a changed workflow: `replay`

Change a check, a role, a prompt of a pack or another setting in a copy of `factory.yaml`, and do past jobs again: once
with the settings of today and once with the copy. **Each run costs money**, about as much as the first try of the job.

1. Copy `factory.yaml` to `new.yaml` in the same folder, because paths such as `./my-pack` start there. Change the copy.
   For a changed pack, copy its folder too, and name the new folder in `new.yaml`.
2. Look at what would run. This costs nothing:

```bash
proofmill replay --with new.yaml --max-usd 30 --out bench --dry-run
```

3. Run the same line without `--dry-run`. It ends with the command that compares the two versions:

```bash
proofmill results compare 'bench/old.json' 'bench/new.json'
```

| Word | Meaning |
|---|---|
| `--with FILE` | the changed settings. Changes that you made in the panel count for both versions |
| `--max-usd N` | the most that all runs together may cost. When `usd_per_day` leaves less for today, that counts |
| `--max-runs N` | the most runs, 40 without the flag. A job takes two, so 40 is enough for the 20 jobs that a comparison needs |
| `--out DIR` | a new folder for the two files. `DIR/old` and `DIR/new` are the data folders of the two versions, with the log and the cost of each run and the text of the tickets |
| `job...` | the jobs. Without names: the newest ones that have a result |

- **Nothing of the factory changes.** The command opens no request, merges nothing, and writes to no setting, log, ticket or branch. It reads a copy of the log and works in clones. Because the log does not change, its cost does not count for `usd_per_day` of later runs.
- **Where a job starts:** a merged job from the commit before its merge, every other one from the newest commit that the default branch had when its plan was made. A job whose plan changes several repos is left out.
- **What a job has to pass:** the acceptance checks of its old plan, with both versions, and then all checks of that version: `tests`, `deeper_checks` and `review_agent`. When the new version lacks a check, the command warns: then more tickets can pass just because less is checked.
- It is the first try only. A real job may repair its change after a failed check, and a person may have to approve its plan. So both versions pass fewer tickets here than in real work.
- A job without a verdict, such as after an error of the sandbox, is in neither file. The command names it and ends with an error, and the files hold the other jobs.
- When the money is used up, or somebody ran `proofmill stop`, no other run starts. The files hold the jobs that ran with both versions. A call that is on its way can cost a little more than the cap.
- Below 20 jobs the command says that the sample is too small, before it starts and at the end.
- The built-in review prompt is no setting. Measure it with [`review-score --prompt`](#measure-a-new-review-prompt-review-score---prompt).

### Compare two versions of a workflow: `results compare`

`results compare` reads the two files of a replay, calls no model and costs nothing. It also takes what `results --json`
printed for two data folders with the same tickets:

```bash
proofmill --data old-data results --json > old.json
proofmill --data new-data results --json > new.json
proofmill results compare old.json new.json --max-usd 30
```

```text
old.json: 10 of 20 (50 %) passed, 20.00 US dollars
new.json: 15 of 20 (75 %) passed, 10.00 US dollars
propose: the new version passes more tickets and costs no more than 30.00 US dollars. 5 tickets passed only with the new version, and 0 only with the old one.
This is an estimate from past tickets. A person decides.
```

| Verdict | When |
|---|---|
| `propose` | the new version passes more tickets, and all its tickets together cost no more than `--max-usd`. Without that flag they may cost no more than those of the old version |
| `do not propose` | it passes as many or fewer, it costs more, or some of its calls have no price |
| `not enough data` | fewer than 20 tickets. `--min` sets a higher number, never a lower one |

- **A ticket passed** when its change is merged and did not break anything, or when its request waits for the merge and no check of it failed. With requests switched off, as in a replay, it passed when its change passed every check. What stopped, broke something, was reverted or was closed did not pass.
- **Refused with an error:** two files that are not about the same tickets, by the name of the job; a ticket that still runs or waits for something before its request; and a file that is not from `results --json`.
- Each verdict ends the command without an error. A script has to read the line.
- `propose` means more tickets, also when it is only one more. The two numbers at the end of the line show how many changed sides: 5 to 0 says more than 6 to 5.
- Past tickets were written for the old version, so the result is an estimate and no proof.

### Compare the versions of the factory: `results --by version`

A new model, prompt, setting or version of the program makes the factory different, and not always better. Each job
records a short hash of its setup when it starts, as `setup` in the record `gate.start`. The report groups the tickets by it:

```bash
proofmill results --by version
proofmill results --by version --days 90 --project Shop --json
```

```text
version 3f9c1a07be52: 40 tickets, the first on 2027-01-04
  a request at the first try                   30 of 40 (75 %)
  ...
  cost for each ticket                         1.10 US dollars

version b81d5e6620fa: 40 tickets, the first on 2027-01-18
  a request at the first try                   14 of 40 (35 %)
  ...
  compared with 3f9c1a07be52                   worse
     clearly lower: a request at the first try, 14 of 40 (35 %), before 30 of 40 (75 %)
```

Each block has the first four numbers of [the report](#see-whether-the-factory-works) and the cost. The setup with the
oldest ticket comes first, and each one is compared with the recorded setup before it:

| Verdict | When |
|---|---|
| `worse` | at least one of the four numbers is clearly lower, also when another one is clearly higher |
| `better` | at least one is clearly higher, and none is clearly lower |
| `no clear difference` | neither. That is no proof that both are equally good: more tickets may still show a difference |
| `too few jobs` | one of the two sides has fewer than 20 tickets that got a request or ended. What still runs or waits for its plan is shown and does not count here |

**When a difference is clear.** Two shares are never quite the same, so the report asks whether chance alone could
explain the distance. It uses the two-proportion z-test with a pooled share, and a difference is clear from 2.58 standard
errors on. Without a real change, chance gets there about once in 100 comparisons of one number. With 20 tickets on each side, 16 before and 8
now is clear, and 16 before and 9 now is not. With 400 on each side, 60 % and 50 % is clear. A number counts only when its own
`m` is at least 20 on both sides, so with few merged tickets only the first number decides.

- The cost is shown and does not decide. A cheaper setup that is `worse` is still `worse`.
- The hash covers the program file, which holds the built-in prompts, the models, the features, the limits without
  `transcript_days`, the extra protected classes, the prompts and skills of the packs, and the settings of the project
  without its name, its tickets, its repos and `close_ticket`. So projects with the same setup share a group. Every new build
  of the program is a new version, also when only its docs changed.
- A ticket belongs to the last setup that was allowed to start it before its first request. When a plan waited for
  a person, that is the setup that made the plan, because going on with it is no new start.
- Tickets of an older log, and jobs whose program file or pack could not be read, stand under `version not recorded`.
  This group gets no verdict and is never compared with another one.
- The setups ran on different tickets at different times. Harder tickets look like a worse factory, so read the
  tickets before you blame the setup.
- It only informs. Nothing is changed or taken back, no ticket is written, and `worse` ends the command without an error.
- The hash does not say what changed. Your settings file and its history do. `--target` does not go with `--by`.

## See what a ticket was meant to reach: `objective`

`proofmill objective KEY` prints the success checks that the plan of a ticket names, and what the factory
recorded for each one:

```text
shop-12  Export invoices as a CSV file
read from: the audit log
change: merged and good
expected: the accountant gets one file with all invoices
success checks: 2, passed: 1, failed: 0, skipped: 0, not recorded: 1
  passed        the file has a line for each invoice = go test ./billing -run Export
  not recorded  an empty month gives an empty file = go test ./billing -run Empty
```

KEY is the name of the job, as in `proofmill results --json`. The command reads the newest plan, and the last
attempt in each repo, from the audit log. That works for a ticket of each tracker once a job has a plan for it.
Before that, it can only read a [ticket file](../connect/README.md#trackers) with that key.

- The command runs no check, also none that a ticket names. It writes nothing to the audit log and changes no ticket.
- A ticket that names no check is `unknown`. A check without a result is `not recorded`, never `passed`.
- When the last attempt in a repo was refused, such as by the reviewer, a line says so, because its checks may have passed.
- These are the checks of the factory's own attempts. They say that the change does what the plan asked for, and not that people
  use it. Whether the objective is reached is a person's decision.

## Print a roadmap

`proofmill roadmap` prints the jobs of the factory as a roadmap in Markdown. Like `results` it reads only
the audit log. It writes no file and changes no ticket, so send its output where you want it:

```
proofmill roadmap                        the tickets that began in the last 30 days
proofmill roadmap --days 90 > ROADMAP.md
```

| Section | Which jobs |
|---|---|
| Next | those that wait for a person: a plan to approve, a request to merge, or something else that holds them back |
| In progress | those that a run works on |
| Shipped | those that are merged, also when nobody checked the target branch or the merge broke something |

- Each line has the key of the job, the title of the ticket and the links of its merged requests. The title is
  missing when the log has none, such as before the job has a plan.
- Jobs that were reverted, closed without a merge or stopped are left out. `proofmill results` counts them.
- Tickets that the factory has not begun are not in the log, so they are not here either.
- The job with the newest record comes first in its section. That is no priority: a person decides the order of
  the roadmap. No date is printed, because the log does not promise one.

## Look at the target branch after a merge

This needs no settings and no timer. When `run` or the panel looks at the requests, it also asks the forge
for the checks of each merged commit, until they pass or 7 days are over.

| Checks of the merged commit | What the job shows |
|---|---|
| passed, and `settle_minutes` (10) are over | good. This ends the watch for good |
| failed | broken, with the link and the end of the log |
| failed, and those of the commit before failed too | not checked: nobody can tell whether this change broke something |
| still running, cancelled, or none | good when a newer commit passed (see below). Otherwise waiting, and after 7 days "not checked" |

- Many CI systems cancel the run of a commit when a newer one arrives. When the merged commit has no result after
  `settle_minutes`, or its run is not done an hour after the merge, the factory looks at the
  newest commit of the target branch that contains it. When the checks of that commit passed, and still pass
  `settle_minutes` after the factory first saw that, the job is good, and its record names that commit. When the
  branch gets another commit in that time, the time starts again. When the checks failed or are not done, that says
  nothing about this change alone, and the job keeps waiting, until 7 days are over. A clone proves that the merge
  is in that commit, so a commit on another branch or after a force push does not count. A result of the merged
  commit itself always comes first.
- A broken result is recorded and shown. The factory reverts nothing, and takes no right away from the class of
  the job. When the checks pass in a new run, the job becomes good.
- With `repair_main: true` in the project the factory also [repairs the branch](#repair-the-main-branch).
- **Draft a revert** on the page of the job does the same as `proofmill undo <job>`. It needs the right to
  start a job. A person still reads and merges the draft. To take the draft back, close it.
- To switch the check off, write `after_merge: { on: false }` under `features`. This also stops the watch
  with targets. Then a merged job shows "merged and not checked".
- A repo with `targets` (below) is watched by `proofmill after-merge` and not here. So is a factory whose
  `after_merge` is a program of your own.
- The token needs the right to read checks. On GitHub a fine-grained token cannot read check runs; use the
  token that the [guide](../guides/github.md) describes.
- For the commit before, the factory clones the repo once, only after a failure. For a newer commit it clones the
  repo only when the checks of that commit passed and `settle_minutes` are over.
- After a fast-forward on Gitea and GitHub the checks of the request count for the target branch too.

### Repair the main branch

`repair_main: true` in a project, or `auto_mode: true`, lets `proofmill run --watch` repair the target branch when
its checks fail after a merge of the factory:

1. The failed checks run once more. When they pass, the job is good, and its page says that a check failed only
   once. Only the newest commit of the branch is checked again: when a newer one is there, the factory first waits
   for its result, up to an hour. Gitea has no call for a repeat, so there the next step comes at once.
2. When they fail again, the factory writes **one ticket** with the labels of the project. It names the job, the
   commit and the checks, and holds the end of their log. This ticket goes before all others, also in a round that
   has begun. The repair is a job like any other, with a plan, tests, a review and a request.
3. When the checks pass on a newer commit of the branch, the first job is good. It does not matter who repaired it.

Until then the job does not stand under "What needs a person now". It comes back there when the repair broke the
branch too, when somebody drafted a revert, or when no ticket can be written: the tickets are files, on Jira or on
Linear, the project picks them with a `query`, or the account may not set labels. A repair that stops stands
there as a job of its own.

- Each merged commit gets one repeat and one ticket. Merges that fail while a repair is under way share its ticket
  for a day.
- A log that holds a secret is not copied. The ticket then says so and has the link only.
- The factory merges the repair only where it merges other changes too. In auto mode it does so while the broken
  branch holds back every other merge. A repair of the CI or of another protected class waits for a person.
- The token must be allowed to write issues with labels, and on GitHub to run Actions again. Without the second
  right the repeat is left out.
- `proofmill stop` stops this too. To switch it off, take `repair_main` out. A ticket that is written already stays:
  close it, or take its label away.
- What happened is in the log as `main.rerun`, `main.ticket` and `main.kept`.

## Write a ticket for a cause that comes back

`proofmill detect --write` looks in the audit log for a cause that stopped or repeated **three different jobs** of
one project in the last 7 days, and writes one ticket about it. It is off by default:

```yaml
features:
  detect:
    on: true
    own_problems:
      Shop:                       # the name of the project
        repo: acme/factory        # on the tracker connection of the project
        label: false              # true: a job may take the ticket
```

One cause needs only **two jobs in a row**: a check of a pack that already fails without a change. It stops no job, but
the check counts as skipped, so nothing merges alone. The first page and `proofmill doctor` name the project, the
check and since when, also without this feature, and the line goes away after a job in which the check passes. The
ticket for it names the check and up to 10 failed tests, in letters, digits and a few signs only.

The ticket for any other cause names the cause, how many jobs it hit, these jobs and the step that failed in each. It holds only fixed
words of the factory and the names of the jobs: no log, no text of another ticket and no name of a check. The name of
a job holds the name of its repo, so **name no public repo here for a project that is private.** Read the
rest on the pages of the jobs. The command prints the address of the ticket, or says why it wrote none.

- A job counts once for each cause, also when a later run of it succeeded. A run that ended because somebody stopped
  the factory, closed the ticket or took its label does not count.
- There is one ticket for a cause while it is open in that repo, and at most one new ticket for each data folder and
  day (UTC). A call that was cut off uses up its day too, and the next one looks for its ticket first.
- After you close the ticket, only what happened since it was written counts, so a new one needs three other hits, or two
  for a check that fails without a change. Those
  from before your repair count too.
- Not counted: a cause that the factory does not know, a limit that was used up, the word of a person or the policy, and
  a repair after a check, the CI or a merge conflict, because that is the normal way of a job.
- A job for such a ticket never counts, so it cannot lead to another one.
- When the tracker cannot be read, nothing is written there, and the other projects still get their turn. A project without an entry gets no ticket. It works with
  tickets on GitHub, GitLab and Gitea, and the token must be allowed to write issues in that repo.
- Without `label: true` the ticket waits for a person. With it, the ticket gets the labels of the project that reads
  its tickets from that repo, or else those of the project itself.
- It needs a role that may start work, and writes nothing after `proofmill stop`.
- What happened is in the log as `detect.write`, `detect.ticket` and `detect.none`.

To switch it off, set `on: false`, or take the project out of `own_problems`. A ticket that is written already stays.
Nothing calls the command by itself in this version, so run it by hand or from a timer of your own. It does not take
`--findings`: the tickets for [findings](../config.md#detect) are still only printed.

## Watch a release and undo it

With targets the factory also looks at what runs, and it drafts the revert by itself.

```yaml
features:
  after_merge:
    on: true
    settle_minutes: 10                # a good answer counts only after this time, default 10
    argocd_token: "env:ARGOCD_TOKEN"  # only for argocd; a token with read access is enough
    targets:
      team/shop:
        - { kind: pipeline, ref: main }
        - { kind: http, ref: "https://shop.example.com/healthz", expect: "ready" }  # expect is optional
        - { kind: argocd, ref: "https://argocd.example.com/api/v1/applications/shop" }
        - { kind: terraform_state, ref: "./plans/shop.json" }
```

`proofmill after-merge` looks at every merged job once and ends. Run it from a timer. `proofmill
after-merge <job>` looks at one job. After its usual lines it prints the revision that Argo CD last
called healthy and synced for that job, or that none is known:

```text
last healthy revision of factory-shop-1: 3f786850e387550fdab836ed7e6dc881de23001b
no healthy revision is known for factory-shop-1
```

The revision comes from the audit log, so it is also printed after the watch of the job has ended. Every
healthy and synced answer of an `argocd` target is stored there as `release.healthy`, also before
`settle_minutes` are over, so it can be the version before the merge. An external watcher stores none.
The factory proposes and runs no rollback to it.

A job has the name that `run` prints as `ticket`. For a tracker with numbers that is project and number,
such as `factory-shop-1` for issue 1 of `factory/shop`. Every command here needs that name. With the
number alone it stops and says which job you may mean.

| Answer | What happens |
|---|---|
| healthy, and `settle_minutes` are over | the watch of this job ends for good |
| pending: no pipeline result yet, old plan, forge or Argo CD away | nothing; the next run asks again |
| broken: the pipeline failed | at once a **draft** request that reverts the merge, with the reason in it |
| broken: three tries at an `http` address without a 2xx status or without the text in `expect`, a degraded or failed Argo CD application, a plan with errors or changes | the same draft, but only when it is still so after `settle_minutes` |

- `pipeline` means the pipelines or statuses of the merged commit. `ref` is only its name in the
  output. On GitLab only pipelines of the default branch count. Gitea and GitHub cannot tell them
  apart: after a fast-forward on Gitea a status of the request counts for `main` too.
- The draft takes back the whole request, whichever way it was merged: with a merge commit, squashed,
  rebased or fast-forwarded, together with commits that a person added to it.

- The factory never merges the revert. For Terraform files the draft says that a revert of the code
  changes no real resource by itself, and that a new plan and a person are needed.
- `terraform_state` reads a file or address with the output of `terraform show -json <plan>` or
  `tofu show -json <plan>`. Your pipeline makes the plan after the merge; an older one is not used. The factory does not run
  Terraform here and needs no cloud login.
- `http` and `argocd` need a whole address with `http://` or `https://`, and each repo in `targets` must be
  a repo of a route. `doctor` says so when it is not.
- `expect` is for `http` only: text that must appear in the answer, exactly as written, with capitals and spaces.
  When a 2xx answer lacks it, the target fails, and its detail line shows the expected text and the seen text, each on
  one line and cut after 500 bytes. A known token is replaced, and a text with something else that looks like a secret
  is withheld. Without `expect` any 2xx status is good.
- `argocd` with a release in another repo: set `settle_minutes` longer than Argo CD needs to notice it.

`proofmill undo <job>` drafts the same reverts because you ask, for every repo of the job and in
reverse merge order. If one of them cannot be reverted, for example because a later change touched the
same lines, nothing is pushed for any. A repo whose request is not merged, or whose revert a person
already merged or closed, is left out, and the output says why. It never forces a push and never moves
a branch that exists. As soon as a draft is open, the class of the job loses its right to merge alone.
For a planned exercise, use `proofmill undo --practised <job>`, which counts as the practised revert
instead.

`proofmill suspects <job>` helps you to decide what to take back. It lists the merged requests of the
job that came before its first broken record, newest first, each with its repo, address and time of the
merge. When the forge did not say that time, the time of the record in the audit log counts. The list is
only a hint: the order in time can point at the wrong change, so read the changes before you revert one.
The command reads the audit log and nothing else. It changes nothing, opens no revert and needs no
setting. For a job with no broken record, or with no merge before it, it says that there is no suspect
and ends with an error.

### Print the timeline of a broken release

`proofmill timeline <job>` prints what happened to one job, in time order: each merge, each recorded check
after a merge with what it saw, each step of a [repair](#repair-the-main-branch), and each revert that the
factory drafted or tried to draft. It is the start of a postmortem. The text of each draft revert names this
command too.

- The output is a draft. A person writes the cause and the impact. Nothing is written to a file, filed as a
  ticket or sent.
- For a merge, the time is the one of the forge, or the time of the record when the forge did not say it.
- A job with no broken record is refused with an error and no timeline. A check that was `unclear` is not broken.
- The end of a log and the words of a target are text from outside. They are printed as text, without control
  characters. A known token or something else that looks like a secret was taken out before it reached the
  audit log, but read the text before you give it to others.

## See which alerts fire now

This is off by default. Name one source of alerts to use it:

```yaml
features:
  incidents: { on: true, source: "https://alerts.example.com/api/v2/alerts" }
```

`proofmill incidents` asks this address once, without a token, and prints one line for each alert: the time since
which it fires, in UTC, and its name.

```text
2026-12-30T08:15:00Z  ShopDown
```

| The source | What the command prints |
|---|---|
| lists alerts | the lines, as a fenced block of plain text, because the text of an alert comes from outside |
| answers with an empty list | `no alert is firing` |
| does not answer, sends a redirect or any other status than 2xx, or sends no JSON list | a line that starts with `unknown`, and the command ends with an error |
| is not asked, because the feature is off | that it is off, and the command ends without an error |

The answer must be a JSON list in the form of Alertmanager, with `labels.alertname` and `startsAt`. Alertmanager also
lists silenced and inhibited alerts, unless the address ends in `?silenced=false&inhibited=false`.

The command only reads. It creates no ticket, pages nobody, and writes nothing to the audit log. It does not read
metrics, logs or traces.

## See the drift in a plan file

`proofmill drift <plan>` reads a file with the output of `terraform show -json <plan>` or
`tofu show -json <plan>` and lists the resources that differ from the code. For each it says what happened to
it outside the code and what an apply would do. The watch after a merge uses the same list.

- It applies nothing, runs no Terraform and reads no cloud login. A person approves a plan, and your own
  pipeline applies it.
- A plan that was made before the newest merge in the audit log is called old. The command then lists no
  resource and ends with an error, because such a plan says nothing about drift. It compares with the merges of
  all repos, because a plan does not name its repo.
- A file without a `format_version`, and a plan that ended with an error, are refused.
- It ends without an error when resources differ. Read the output, not the exit code.
- Like most commands it needs the config file, and `--data` names the folder with the audit log. When that log
  knows no merge, the command says that nobody checked the age of the plan.

`proofmill doctor` prints one line, such as `drift of acme/shop: none in the plan of 2026-12-28T17:04:32Z`, for
each `terraform_state` target that is a file. It compares that plan with the merges of its own repo only. It is
information and no `PROBLEM:`, and a target that is an address is not asked.

## Approve recovery steps in a runbook

Runbooks are off unless a person adds one. A runbook is a file in your policy repo. It lists what may be done
when a release is broken, for each kind of signal, and who approved it:

```yaml
- name: shop does not answer
  kind: http                # pipeline, http, argocd or terraform_state, as in targets
  approver: Dana Reyes
  steps: [restart_service, previous_release, notify_person]
```

```
proofmill runbook <file>           check the file and print the steps of all kinds
proofmill runbook <file> http      the same, for one kind
```

The command only reads the file. It runs no step, and no other part of the factory reads a runbook. Like most
commands it needs a `factory.yaml` that can be read.

| Step | What it means |
|---|---|
| `rerun_pipeline` | run the failed pipeline once more |
| `restart_service` | restart the service, with the same release |
| `pause_rollout` | stop the rollout where it is |
| `previous_release` | put the release before this one back |
| `draft_revert` | draft a request that reverts the merge |
| `notify_person` | tell the person on call |

One bad entry refuses the whole file, and the error names the entry and the reason: an approver that is missing
or blank, a field that is not in the example, two entries with one name, or any other step. So a runbook cannot
hold a shell command, delete data, force push, destroy or drop anything, and it cannot change the policy, the
checks or the sandbox.

The approver is a name in the file, and the factory does not check who wrote it. Protect the policy repo, so that
a second person reviews each change.

## Memory

```yaml
features:
  memory: { on: true, repo: team/lessons }   # on the same forge as the code
```

A lesson is a file in that repo: `lessons/<owner>/<repo>/<name>.md`, at most 4 KiB, at most 20 for one
repo. Only a file that a person merged to the default branch is ever used. Without `repo` there are no
lessons. The job may be one that was refused: then no request of it exists, and its lesson matters most.

```
proofmill lesson draft <job>                    prints a lesson from the stop of a job, for you to finish
proofmill lesson propose <job> <repo> <file>    a request that adds the lesson and its replay
proofmill lesson replay <repo> [lesson.md]      does it help? three runs with it and three without
```

The draft names the cause of the stop and the checks that failed last. It holds no text of the ticket, so a
check of the plan has only its number there: its name can come from the ticket. The draft is refused for the
same reasons as a proposal, writes nothing and opens no request. Save it, add what you know, and pass the
file to `lesson propose`. For a job that did not stop it prints `no failure to learn from`.

A replay repeats the job of the lesson from the same base commit, and its planner sees no later commit. The lesson stays only when more runs
pass with it than without it, and most runs with it pass. Otherwise, also when it makes no
difference, the command drafts a request that removes it, and a person decides. Three runs show a
clear effect only. Like a job, it gives the writer the text of the packs and hides
[hidden scenarios](../judge/README.md) from it.

A lesson from a ticket or a repo is hostile text until somebody has read it. Read it like code.
A job that changes a file below `lessons/<owner>/<repo>/` has the class `factory_policy`, so it never merges alone,
also when the lessons are in the same repo as the code.

### Lessons that the factory drafts by itself

```yaml
features:
  memory: { on: true, repo: team/lessons, learn: true, learn_usd_per_day: 2 }
```

With `learn: true`, off by default, `proofmill run --watch` learns from its own trouble:

1. It takes a job of one repo that needed three tries or more and was merged, or that stopped, the newest first.
   Each new try of a step or of the writer counts, in all runs of the job. A job without news for 30 days, one
   whose next run goes on with it, and one with a request from `lesson propose` are left alone.
2. It drafts a lesson without a model, from fixed words about each cause, the names of the checks that failed, and
   the planned files that the repo had already. A name that the ticket contains, or that has three words of the
   ticket in a row, is left out, and so is the reason from the log.
3. It does the job again, three times with the draft and three times without it, on top of the merged lessons.
4. When the draft helped, by the same rule as above, a draft request in the lessons repo adds it. The request says how
   the replays ended, such as `3 of 3 replays passed with the lesson, 1 of 3 without it`. Nothing uses the lesson
   before a person merges it.

A draft that did not help leaves only the record `lesson.learned` in the audit log. Each job gets one verdict, and no
second draft. When a server is away or a check says nothing, the work begins again later; after the third such
failure, or at once when another try cannot help, the record is `lesson.unjudged` with the reason.

**Money.** The replays of a day (UTC) cost at most `learn_usd_per_day`, 2 US dollars by default, and they count
towards `usd_per_day` too. When either is used up, the replay that runs ends and none starts before the next day, which
goes on with the replays that are left. A replay may also cost no more than `usd_per_run`. When a single replay costs more
than it may, the job is given up, so raise the limit if the log says so. The use is booked under `learn:<job>`, belongs to no
project, and does not change the cost of the job. A call that was under way at the limit can go a little over it.

**Tickets come first.** A replay runs only in a place of `parallel` that is free, one at a time. When a ticket wants the
place, the replay ends and is done again later; what it cost is spent. While no job works, the round stays open for
the replays and looks for tickets at the interval of `--every`. No replay starts after `stop` or `drain`, during a pause of the breaker,
or after a change of the settings file, until the next round.

**Turn it off** with `learn: false`, or `learn_usd_per_day: 0`. The commands above work as before, and merged lessons stay in
use. To take a merged lesson away, remove its file from the lessons repo.

Jobs that change several repos are not learned from yet.

## Add a provider, a pack or an engine

`proofmill kit guide` prints the whole guide ([source](../../../factory/provider/guide.md)).

Another factory can write the change. It is a provider of the port `sandbox`:

```yaml
routes:
  - engine: "exec:./other-factory"
features:
  sandbox: { on: true, engine: { timeout_s: 1800, env: { OTHER_TOKEN: "env:OTHER_TOKEN" } } }
```

It gets the source, the name of the repo, the plan and the limits, and gives back a patch. `timeout_s` can
be longer than the ten minutes of our own sandbox. The patch passes the same path
rules, secret scan, tests, gates and audit as any other. What it says about its own checks is ignored.

An external program runs as the user of the factory, not in the sandbox. Start it in a container if
you do not trust it.

`proofmill audit-mirror` copies new audit records to `features.audit.provider: "exec:..."`. The local log
stays the first one. The command stops when old records in it changed.

## MCP

```json
{"mcpServers": {"proofmill": {"command": "proofmill", "args": ["--config", "/path/factory.yaml", "--data", "/path/data", "--role", "viewer", "mcp"]}}}
```

The client gets the rights of `--role` and no more. The person who starts the server sets the role;
the client cannot change it.

| Tool | Needs the right to |
|---|---|
| `list_jobs`, `get_job`, `check_config` | read |
| `undo_job`, `propose_lesson` | start; both only open drafts |

No role gets a tool that approves, merges or changes the config. Every call of a tool is in the audit log, also
one that names no known tool, has wrong arguments or cannot be read (`mcp.refused`). When an argument holds a secret, or
a token of the config, the log keeps only the kind of the secret. It is recognised by its form or its
exact value; a coded one is not.

## A company's own setup

[examples/overlay-company](../../../examples/overlay-company/README.md) keeps config, packs and policy in
a private folder that can make the shared config stricter and never weaker.

## Tests

```bash
go test ./e2e/learn
```

```bash
PROOFMILL_LEARN_KIND=1 go test -timeout 25m -run ArgoCDReleases ./e2e/learn
```

The second one makes a kind cluster of its own with a real Argo CD and removes it. It needs kind,
kubectl and about 3 GB of memory. The reverts on a real GitLab need about 4 GB:

```bash
PROOFMILL_E2E_GITLAB=1 go test -timeout 60m -run GitLabReverts ./e2e/connect
```

[fresh-agent](fresh-agent/README.md) records how an agent without any knowledge of this repo added a
provider.
