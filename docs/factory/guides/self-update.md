# Let the factory update itself

`proofmill-update` is a small program beside the factory. It takes a newer version, watches it, and goes back when
the new one is worse. It is off by default.

> **The risk:** a version that nobody looked at runs on your machine with the credentials of the factory. Turn it on
> only for a repo whose main branch and checks you trust that far.

It is for a factory that runs as a program on a machine, as `proofmill run --watch`. With Compose or Helm use the
[upgrade guide](upgrade.md).

## What it does

A timer starts it every few minutes. Each time it does one of these things and ends:

1. **Nothing**, when it is off, when it did something in the last 24 hours, or when no factory runs or somebody
   stopped it.
2. **It chooses** the newest commit that is on the main branch, contains the running version, and has only passed checks. A
   check that failed, was canceled or still runs counts as not passed. It builds the program while the old one works on.
3. **It lets the jobs end.** The factory gets the same order as from `proofmill stop`: no job starts, and running jobs
   go on to their end. When they need longer than `busy_minutes`, the update is put off to the next day.
4. **It ends the old version**, keeps its program and a copy of the data, and starts the new one.
5. **It watches** the new version for `watch_minutes` while it works, and runs the trial job.

It goes back when one of these is true:

| Sign | What it means |
|---|---|
| no sign of life | the process is gone, or its next round is more than 10 minutes late. A round that hangs in its middle is not seen yet |
| the breaker trips | `failed_jobs` or `broken_mains` reached its threshold since the update |
| the trial job fails | your command ended with an error |
| its rounds fail | no round has worked for twice the time of the watch |
| the audit log is damaged | then nothing can be counted any more |

A version that was taken back is never tried again. The next commit is a new version. When something on the machine is at
fault, such as a full disk, the old version comes back too, but the new one may be tried again.

While a person has stopped the factory, the time of the watch does not run, because a factory that does nothing proves nothing.
A person can also [drain](../run/README.md#after-a-drain) the new version during the watch. That is no fault of the version: nothing goes back, the saved
work stays, and the watch begins again when a person starts the factory.

What happened stands in the audit log as `update.began`, `update.stays`, `update.failed`, `update.went_back`,
`update.put_off` and `update.down`, each with one sentence in `text`. The updater prints the same sentence.
`update.down` means that no version runs and a person has to look.

## What goes back, and what stays

Back to the copy: `format`, `leases.json`, `requests.json` and the folders `route-*`. That is what the
[upgrade guide](upgrade.md#go-back-one-version) brings back by hand too. What the new version had left there moves to
`backup-update-<time>-<commit>` in the data folder.

Everything else stays as it is now. That matters most for the audit log: the money that was spent, the requests
that were opened and the orders of people are true, whichever version wrote them. The settings of the panel, its logins and
a stop by a person stay for the same reason.

One case is different. When the new version **cut or changed** the audit log, the log from the copy counts again, and
the damaged one is kept as a whole in the `backup-update-...` folder. Its last records then count for no limit on money.
So the old version runs but starts no job, until you have looked at the damaged log and run `proofmill start`.

The jobs that the bad version worked on end at once. A version that hangs is killed after two minutes, and then a model call of
it can go on until it ends by itself. Their tickets start again with the old version. A request that is open
already is found again and not opened twice.

## Set it up

You need `git`, `go` and `cp` on the machine. Build both programs in a clean clone of the main branch, because the updater reads
the commit of the factory from its program:

```bash
CGO_ENABLED=0 go build -trimpath -o bin/proofmill ./cmd/sortie
```

```bash
CGO_ENABLED=0 go build -trimpath -o bin/proofmill-update ./cmd/proofmill-update
```

Make a folder for the updater, outside of the data folder, and write `update.json` into it:

```json
{
  "on": false,
  "source": "https://github.com/itumor/proofmill.git",
  "checks": "https://api.github.com/repos/itumor/proofmill",
  "min_checks": 9,
  "program": "/srv/factory/bin/proofmill",
  "args": ["--config", "/srv/factory/factory.yaml", "--data", "/srv/factory/data", "run", "--watch"],
  "data": "/srv/factory/data",
  "trial": ["/srv/factory/updater/trial.sh", "{program}", "{folder}"]
}
```

| Setting | Default | Meaning |
|---|---|---|
| `on` | `false` | Without it nothing begins. An update that has begun still comes to its end. |
| `source`, `branch` | , `main` | Where git gets the code. |
| `checks` | | The repo in the API of GitHub. Other forges do not work yet. |
| `min_checks` | | How many checks have to have passed at least. Set it to the number that your CI has, so that a commit whose checks did not all appear yet is not taken. |
| `program`, `args`, `data` | | How the factory runs. All paths are absolute. `args` names the same data folder as `data`. |
| `trial` | | A command. `{program}` is the new program, `{folder}` a folder for this update. It gets as long as the watch and at least 30 minutes. |
| `watch_minutes` | 30 | How long the new version is watched. |
| `busy_minutes` | 120 | How long running jobs may take to their end. The factory starts no job in this time. |
| `breaker` | | Thresholds with the names and defaults of `features.breaker`, such as `{"failed_jobs": 3}`. |

Without a token GitHub answers 60 calls in an hour, and one look takes up to ten. A read-only token in the variable
`PROOFMILL_UPDATE_TOKEN` lifts that. The variables that your factory needs have to be there for the updater too, because
it starts the factory.

### The trial job

A trial job has to show that the whole way from ticket to request still works. It must not use the data folder of the
factory. This one uses the forge and the sample worker of the quick start, so it needs Docker and no model. Copy the folder
`examples/quickstart` to `/srv/factory/updater/quickstart`, and save this as `trial.sh` next to it:

```sh
#!/bin/sh
# trial.sh <program> <folder>: the first ticket of the quick start has to reach a request.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
eval "$(sh "$here/quickstart/start.sh")"
"$1" --config "$DEMO/factory.yaml" --data "$DEMO/data" run >"$2/trial.json" || true # the second ticket is refused on purpose
sh "$here/quickstart/stop.sh"
grep '"factory-shop-1"' "$2/trial.json" | grep -q '"opened"'
```

### The timer

Every 15 minutes is enough. The updater ends at once when another one still works. The timer must not end what the updater
started:

- **systemd:** a service with `Type=oneshot` and `KillMode=process`, and a timer with `OnUnitInactiveSec=15min`.
- **launchd:** `StartInterval` 900. The factory gets a session of its own, so it lives on.
- **cron:** `*/15 * * * *`.

Only the updater may start the factory again after it ended it. A supervisor that restarts it by itself does no harm, because the
updater holds `run.lock` while it changes something, but its command has to be the same as `program` and `args`. After
a restart of the machine somebody else has to start the factory: the updater does that only in the middle of an update. A
machine that restarts during the watch looks like a version without a sign of life, and the update is taken back.

## Who may change the updater

No job of the factory. Its folders `cmd/proofmill-update/` and `factory/selfupdate/` have the protected class
`factory_policy`, so a change of them always waits for a person. The updater replaces the program of the factory and never itself: a new updater runs only when
a person builds it and puts it in place. It uses the packages `factory/audit` and `factory/control`, so read what
changed there before you build a new one. When the format of the audit log changes, build the new updater first.
An old one cannot read such a log, and takes the version back.

## The copies

The updater removes nothing. Each update leaves a folder in `updates/` with both programs and a copy of the data, and each bad version a
folder `backup-update-...` in the data folder. Remove old ones yourself. On macOS a copy shares its blocks with the original
and needs little room. The updater begins nothing when the disk has less room than one whole copy and 2 GB.

`factory.log` in the folder of the updater holds what the factory prints. `state.json` says at which step an
update is; the next updater goes on there after a crash.

## The first run on a real factory

Do this once with a person beside it, before you leave `on` at `true`.

1. Look which commit runs, and that the main branch has a newer one with passed checks: `go version -m /srv/factory/bin/proofmill | grep vcs.revision`.
2. Store the position of the log somewhere else: `proofmill --data /srv/factory/data audit checkpoint`.
3. Run the trial job by hand with the program that runs now. It has to end with 0: `sh /srv/factory/updater/trial.sh /srv/factory/bin/proofmill /tmp; echo $?`.
4. Run the updater with `"on": false`. It prints `updates are off`.
5. End the panel of the factory if it runs. It is a process of its own, and the updater does not update it.
6. Set `"on": true`, and start the updater in a terminal: `/srv/factory/bin/proofmill-update --dir /srv/factory/updater`. It prints
   that the update began, and more than 30 minutes later that the new version stays.
7. Check it: the command of step 1 shows the new commit; `proofmill audit verify` with the position of step 2 prints `valid`; the folder in `updates/`
   has `old`, `new` and a folder `data-...`; a ticket that was in work goes on; no ticket has a second request.
8. Practise the way back on another day: put `"trial": ["false"]` into `update.json`, and start the updater again. It says that the version is taken back.
   Check the same things, and that the old commit runs. That version is not tried again, so put your trial back and wait for the next commit.
9. Start the panel with the new program, and only then set up the timer.

To end it all, set `"on": false`. To go back by hand, follow the [upgrade guide](upgrade.md#go-back-one-version) with the program and the data of
the folder in `updates/`.
