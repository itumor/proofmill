# Auto mode, from ticket to closed ticket without a person

With auto mode a project does everything itself that the factory can do: it tries again after a failure,
solves merge conflicts, merges when every check passes, and closes the ticket. It is off by default. Turn it on
only for a project whose checks you would trust without looking. The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real).

> **The risk:** nobody looks at a change before it is on the main branch. A mistake that neither your checks nor the second
> model find goes there too, with everything that your CI releases from it.

## What to set up first

1. **Checks that can fail.** Nobody looks before the merge, so the CI of the repo is what holds a mistake back.
   A repo without a CI always waits for a person.
2. **Protection of the main branch** on the forge, with the CI as a required check. The factory merges with its
   own token and does not go around that rule.
3. **Who may set the label.** Whoever can label a ticket starts work that can reach the main branch. On GitHub
   that is everybody with the role triage or more. The factory merges at once only when everybody who wrote the
   ticket or set its label may also write to the repo, and never for tickets from Jira, Linear or files.
4. **A second model** with the role `reviewer`. Without its review nothing merges at once.
5. **Both limits of money,** `usd_per_run` and `usd_per_day`. They always count, also in auto mode. When one is
   `none`, the page says so in clear words.
6. **A way to see a bad release:** targets for [`after_merge`](../learn/README.md#watch-a-release-and-undo-it).
7. **Some time with a person.** Let the project run at the [level](../govern/README.md#autonomy) `shadow` or `auto` first. The page Autonomy then shows how
   often the factory would have been right.

Then ask whether the project is ready to run without people:

```bash
proofmill dark check <project>
```

It prints one line for each condition, `met`, `not met` or `not known`, and what to do:

| Condition | When it is met |
|---|---|
| A CI on the main branch | after the last merge of the project that the log knows about, checks finished in each of its repos |
| A reviewer with another model than the writer | no writer uses a model of the reviewer, also not one for a label, a profile or a failover |
| Both limits of money | neither `usd_per_run` nor `usd_per_day` is `none`; the defaults count |
| `after_merge` | the feature is on |
| Scenarios | `scenarios: true` in `features.tests`, and the feature is on |
| A request at the first try | at least 80 % of the tickets |
| Checked after the merge | at least 95 % of the merged tickets |
| Still good 7 days after the merge | at least 95 % of the tickets that were merged at least 7 days ago |

The last three are the numbers of `proofmill results` for the tickets that began in the last 30 days. With fewer than 20
merged tickets they are `not known`, and the last one also with fewer than 20 that are old enough. The targets are fixed.

The command only reads the settings and the audit log, and turns nothing on. [Dark](dark.md) asks the same conditions. It ends with the exit code 0 only when every
condition is met: `not known` never counts as met. It does not check the points 2, 3 and 7 above, so look at them yourself.

## Turn it on

Open **Setup** in the [panel](../govern/README.md#web-panel) and press **Automation** beside the project. Only an admin can save.
The page has one switch for everything, and the single ones. In `factory.yaml`, their keys go into an entry of `routes`:

| Switch | In `factory.yaml` | Without it |
|---|---|---|
| Auto mode | `auto_mode: true` | the single switches count |
| Try again after a failure | `recover: 3`; 0 is off, but in auto mode it means `limits.repair_rounds` | `limits.repair_rounds` counts |
| [Solve merge conflicts](../run/README.md#merge-conflicts) | `resolve_conflicts: true` | a person solves them |
| [Repair the main branch](../learn/README.md#repair-the-main-branch) | `repair_main: true` | a person repairs it after a merge that broke it |
| Who merges | `autonomy:` with a [level](../govern/README.md#autonomy): `propose`, `auto` or [`auto_now`](../govern/README.md#merge-at-once) | a person merges |
| Close the ticket after the merge | `close_ticket: false` turns it off | it is on |

The review says what will happen without a person and what still waits. Each step that lets the factory merge more
needs an extra tick. Auto mode does not change the single switches. When you turn it off, they count again as they were.

A change counts from the next job, also while the factory runs. A switch that you turn off counts at once
for merges, and so does a class that you add to `extra_protected_classes`. When you change the labels, repos or
connections of a project during a round, that round keeps its old switches but merges nothing of it without a person.

A project whose numbers are good can go one step further: [Dark](dark.md) adds more protection, and goes back to a
person by itself when the results get worse.

What has to be true for a merge at once, and what a second account for approvals does, is in
[Merge at once](../govern/README.md#merge-at-once).

In a file that `extends` a company file, `auto_mode` and `auto_now` are refused until the company file says
`allow_auto_mode: true`. In a file on its own, `allow_auto_mode: false` forbids them to every project.

## After a merge that broke the main branch

The project merges nothing without a person as long as the main branch is broken. When the checks of its newest
commit have passed for ten minutes, the factory goes back to merging by itself, and nobody looks at it first. The log
says so as `autonomy.on`, with the commit.

One request may be merged while the branch is broken: the one for the ticket that the factory wrote to
[repair it](../learn/README.md#repair-the-main-branch). It needs the same as every other merge without a person: its
own checks, the review of a second model, the CI of its request and an unprotected class, or one that a
[second review](#let-a-second-review-decide) decides about. When the branch is still
broken after that, a person merges until it is green.

After a change that was taken back, or a release that broke, only an admin turns merging on again. To decide that
after each broken branch too, turn auto mode off and use the single switches.

When the merge that broke the branch came after a second review, a person decides about its class from then on, also
when the branch is green again.

## What it never does

These changes wait for a person: deleting data or infrastructure, identity and access, network exposure, secrets,
changes of a production database, the policy of the factory itself, the configuration of the CI, your own
`extra_protected_classes`, and a change that the factory cannot place. For secrets and the policy of the factory no
switch changes that. For the others an admin can [let a second review decide](#let-a-second-review-decide), and
nothing else does: auto mode alone never merges them.

So do a job with several requests, a repo without a CI, a branch that somebody else changed, a request for which
somebody asked for changes, and a request with a conflict, unless the factory solved it first. A plan that your policy
file sends to a person still waits for the approval.

The factory finds these changes by patterns. That is a help and no proof, see [Autonomy](../govern/README.md#autonomy).

## Let a second review decide

> **The risk:** no person looks at a change that can delete data or open an access. The second review is a model. It can be
> wrong, and a revert of the code brings no deleted data back. Choose it only for a class whose loss you can bear, and
> only when you have backups that you have restored once.

By default a person decides about every class in the list above. An admin can choose a second review for one class of one project:

- **On the page:** open **Automation** of the project. **Who decides about dangerous changes** has one row for each class,
  with what can go wrong and how many requests waited for a person in the last 30 days.
- **In the file:**

```yaml
routes:
  - from: { connection: code, labels: [factory] }
    to: { connection: code, repos: [acme/shop] }
    auto_mode: true
    who_decides:
      data_deletion: second_review
```

`factory_policy` and `secrets` cannot be chosen: a factory that may change its own rules has none, and a secret that
reached the main branch cannot be taken back. A file that [extends a company file](../learn/README.md#a-companys-own-setup) can choose it only when the company file says
`allow_auto_mode: true`. The choice counts only while the project merges at once, with auto mode, `auto_now` or dark.

**What the second review does.** When everything else that a [merge at once](../govern/README.md#merge-at-once) needs has
passed, the factory asks a model once about exactly the commit that was judged. The model gets the ticket, the plan, the
whole change, and every place that gave the change its class. For each place it has to say what happens there, whether
that can do harm, and whether it can be taken back. It does not see what the writer or the first review said.

**A person decides** when the review says no to one place, finds anything else, forgets a place, gives no usable answer or
runs into a limit of money. The same goes for:

- a class of the plan that no place of the change shows. The classes of `extra_protected_classes` come only from plans, so
  they always wait for a person, also with `second_review`
- a change that also has a place of another class about which a person decides
- a change with more than 100 such places, with more than 256 KB, or with a part that is no text
- a text in the change, the ticket or the plan that gives the reviewer an order, or that hides characters

The page of the job shows each place with its answer. Nobody asks a second time for the same commit.

**Which model.** The role `second_reviewer` in `models`, or the reviewer when there is none. It is never a model that
writes. [Measure it](../judge/README.md#measure-the-second-review) before you choose it for a class.

**When a merge goes wrong,** the class goes back to a person: after a broken main branch, after a change that was taken
back, and after a sample that a person judged as wrong. That stays so when the project merges at once again. An admin
ends it with the same choice on the page Automation, or with:

```bash
proofmill --role admin second-again "Web shop" data_deletion
```

`proofmill doctor` names the classes that no person decides about, and the first page of the panel lists what merged
after a second review apart from the other merges.

## Keep it running

```bash
proofmill run --watch
```

It does one round after the other: new tickets, jobs that waited, open requests, merges and tickets to close. Between
two rounds it waits one minute, or what `--every` says. When a round fails, the pause doubles each time, up to
about a quarter of an hour, and a good round sets it back. A broken `factory.yaml` does not end it: it goes on
with the last good settings, but merges nothing until the file can be read again. When the money for the day is
used up, no job starts before midnight UTC.

A new ticket starts while other jobs still run, as soon as a place of `limits.parallel` is free: while a job works, the
factory looks for new tickets as often as `--every` says, but not more often than every ten seconds, or up to a minute
with more than four jobs. A ticket that already ran waits for the next round, and so does every ticket after a change
of the switches of its project. Only a ticket that waits for another one, because of `after:`, `hold_overlap` or `orchestrate`, is
asked again in the same round, about once a minute while another job works, see
[When a waiting ticket is asked again](../run/README.md#when-a-waiting-ticket-is-asked-again). With several projects, each has its turn: a project takes new tickets only while one of
those that waited at the start of its turn still waits or works, and then the next project begins. With
`side_by_side: true` in `features.scheduler`, all projects work at the same time and
[share the places](../run/README.md#several-projects-side-by-side). An intake of your own
program is asked once in each turn. `run` without `--watch` takes only the tickets that wait when it begins.

Only one `run --watch` works with a data folder. After a crash or a restart of the
machine it goes on where it was, and no ticket gets a second request. The panel
shows on its first page whether it runs and since when.

The program installs no service. These are examples to copy. Both read the tokens from the file `.env`, which only
your user should be able to read (`chmod 600 .env`). Its lines look like `PROOFMILL_GITHUB_TOKEN=...`.

**macOS,** as `~/Library/LaunchAgents/proofmill.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>proofmill</string>
  <key>WorkingDirectory</key><string>/Users/you/factory</string>
  <key>ProgramArguments</key><array>
    <string>/bin/sh</string><string>-c</string>
    <string>set -a; . ./.env; set +a; exec /usr/local/bin/proofmill run --watch</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ExitTimeOut</key><integer>60</integer>
  <key>StandardErrorPath</key><string>/Users/you/factory/proofmill.log</string>
</dict></plist>
```

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/proofmill.plist
```

To remove it, run `launchctl bootout gui/$(id -u)/proofmill` and delete the file. It starts when you log in.

**Linux.** The service has a user of its own. Make the user:

```bash
sudo useradd --system --create-home --groups docker proofmill
```

Make its folder, and put `factory.yaml` and `.env` there:

```bash
sudo install -d -o proofmill /srv/factory
```

Then write `/etc/systemd/system/proofmill.service`:

```ini
[Unit]
Description=Proofmill
After=network-online.target docker.service
Wants=network-online.target

[Service]
User=proofmill
WorkingDirectory=/srv/factory
EnvironmentFile=/srv/factory/.env
ExecStart=/usr/local/bin/proofmill run --watch
Restart=always
RestartSec=10
TimeoutStopSec=60

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl enable --now proofmill
```

Only that user can write the data folder, so run `stop` as that user:

```bash
sudo -u proofmill /usr/local/bin/proofmill --config /srv/factory/factory.yaml --data /srv/factory/data stop
```

Start again the same way:

```bash
sudo -u proofmill /usr/local/bin/proofmill --config /srv/factory/factory.yaml --data /srv/factory/data start
```

To remove it, run `sudo systemctl disable --now proofmill` and delete the file. The Compose file and the Helm chart
have a timer of their own and need none of this.

## Get a message when a person is needed

`run --watch` can call you, so that nobody has to open the panel to find out that a job waits. Put the address of a
webhook into the environment variable `PROOFMILL_ALARM_WEBHOOK`, such as in the file `.env` from above, and start
the factory again:

```bash
PROOFMILL_ALARM_WEBHOOK=https://chat.example.com/hooks/your-own-address
```

The factory sends a POST with one JSON object, `{"text": "..."}`. Slack takes that as an incoming webhook, and so do
Teams and many others. Without the variable, nothing is sent. Whoever knows the address can write to your channel, so keep it
like a token. No line of the factory shows it.

- **What it tells:** each job that the first page of the panel lists as waiting for a person, such as a plan with a protected
  class, a request to merge, a repair that failed or a merge that broke the main branch.
- **How often:** it looks once a minute. The same job with the same result at the same station is told once, and again after
  24 hours when it still needs a person. When it fails the same way again within the 24 hours, you get no second message.
  A restart repeats nothing: what was told is in `alarm.json` in the data folder.
- **What a message holds:** the job, its project, its result and its station, and otherwise fixed words. The reason is only in the
  panel, because it can hold text of a ticket or a log.
- **When the webhook does not answer:** no round and no job waits for it. After ten seconds the factory gives up, says so in
  its output and tries again at the next look. It follows no redirect.

These messages do not exist yet, so look at the panel for them: a pause of the breaker, a project that fell back from merging
without a person, a disk or a budget that is nearly used up, and a daily summary of what was merged, what it cost and
what waits. A plain `run` sends nothing.

## Stop it

Press **Stop** on the first page of the panel, or run the command below in the folder of the factory. From another folder, name its data folder: `proofmill --data <folder>/data stop`. In a wrong folder it also says `Stopped`.

```bash
proofmill stop
```

It needs the role operator or admin, like `run`. From then on no job starts and nothing merges: the factory looks directly
before each start and each merge. Running jobs go on to their end and may still open a request. **Stop and end the running jobs**,
or `proofmill stop --now`, ends them too, and the next start goes on with them. A merge that the forge has
already begun cannot be called back.

The stop stays after a restart of the program and of the machine, and it also holds for a plain `run` and for `autonomy`.
Only **Start again** or `proofmill start` ends it. Both are in the log, as `factory.stopped` and
`factory.started`. Use the same `--data` as the factory.

## Update the program

Put the new program in the place of the old one, and then run:

```bash
proofmill drain
```

Each job ends after the step that it is in, so no work of a model is lost, and `run --watch` exits with code 0, after 30 minutes at the
latest. The services above start it again by themselves, with the new program, and the jobs go on where they left off. It needs no
`proofmill start`. What sets a drain apart from a stop is in [Stop or drain the factory](../govern/README.md#stop-or-drain-the-factory).

## Breaker for the whole factory

When many jobs fail or main branches break in a short time, something is wrong with more than one ticket. `proofmill doctor`
counts both over all routes from the audit log and says whether a breaker with your thresholds would trip now:

```text
breaker: failed_jobs 5 of 5 in 60 minutes, would trip
breaker: broken_mains 0 of 2 in 60 minutes, would not trip
```

The thresholds stand in `factory.yaml`. These are the defaults, which also count without the block:

```yaml
features:
  breaker: { on: false, window_minutes: 60, failed_jobs: 5, broken_mains: 2 }
```

| Setting | What it counts |
|---|---|
| `window_minutes` | how many minutes back from now the other two look |
| `failed_jobs` | jobs that failed; a job that fails twice counts once |
| `broken_mains` | main branches that broke after a merge of the factory; the same job and repo count once |

With `on: false`, nothing happens when a line says `would trip`. With `on: true`, the factory helps itself:

1. When a threshold is reached, no new job starts in any project, also after a restart. Running jobs go on to their end, and
   `run --watch` still looks at open requests and merges them where a project allows it. To solve a merge conflict or to repair
   the update of a bot is a new job too, so it waits.
2. After 15 minutes one job starts alone as a trial. The others wait until it has ended.
3. When the trial gets its request, the factory goes on, and older failures no longer count for the breaker.
4. When the trial fails, the wait doubles, up to 6 hours, and then the next trial starts. After any other end, such as a plan
   that waits for a person or a killed process, the same wait begins again. A ticket for which nothing had to run is no trial.

`proofmill run` without `--watch` ends with an error during a pause. `doctor` shows the pause and when a trial may start. The
log has `breaker.paused`, `breaker.trial`, `breaker.trial.ended` for a trial without a request, and `breaker.ended`. The breaker
counts from the audit log, so it needs the feature `audit`.

A stop by a person is stronger: it also holds back the trial, and only **Start again** or `proofmill start` ends it. A start does
not end a pause of the breaker. To work without waiting for the trial, set `on: false`; the next round uses it.

## Undo a merge

1. Stop the factory, so that nothing more is built on the mistake.
2. Draft the revert. The first page of the panel names the job:

```bash
proofmill undo <job>
```

3. Read the draft on the forge and merge it yourself. The factory never merges a revert. The ticket opens again in
   the status for review, so the factory does not build the same change once more.
4. Add the check that was missing. Then run `proofmill start`.
5. The project does not merge at once any more, whatever its switches say. When you trust it again, an admin presses
   **Merge without a person again** on the page Automation, or runs `proofmill --role admin merge-again <repo>` for each repo of the project.
   A class that merged after a second review needs a step of its own: `proofmill --role admin second-again <project> <class>`.

An infrastructure change or a change of data is not undone by a revert of the code.

## What to check afterwards

The first page of the panel lists what was merged without a person, what waits for a person and why, and what
failed for good. Look at it each day at first:

- **Merged without a person:** open some of the requests and read them as you would have before the merge.
- **Merged after a second review:** open all of them. These are the changes that can delete something or open an access.
- **Waits for a person:** nobody else will do these.
- **Cost:** the use of today stands beside the limit.
- **The log:** `proofmill --seq N --hash H audit verify` says whether somebody changed it. `N` and `H` come from an earlier `proofmill audit checkpoint`.
