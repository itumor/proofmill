# Upgrade and rollback

No release exists yet. Until then, a new version means: build again from a newer copy of the repo. The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real).

A release is one program (or image) and one data folder. The data folder holds the audit log, the leases and the finished work that has no request yet. Nothing else has to be saved: tickets, plans in tickets, requests and code are in your tracker and forge.

The commands below are for a program on your machine, in the folder of its `data`. Compose and Helm have
[their own way](#commands-on-compose-and-helm) to run the same commands.

## Before

1. Read the part of the new version in `CHANGELOG.md`. "Changed" and "Removed" are what can surprise you.
   After the first release, for a version that is not released yet, run `make schema-compat` in its clone, with the release tags fetched. It prints each required field and each enum value of `factory.yaml` that the latest release has and this version no longer has. It only prints, and it does not see a change of meaning. Today there is no release, so it has nothing to compare with.
2. Store the position of the log somewhere else:

```bash
proofmill audit checkpoint
```

3. Stop the factory. A running job ends, and the next run starts it again.

## Upgrade

1. Put the new program or image in place. Keep the old one.
2. Check the config and the data folder with the new one. This changes nothing:

```bash
proofmill doctor
```

3. Start it: run `proofmill start`, because the stop stays. Then use `run` or `run --watch` as before.

When a release needs another layout of the data folder, its first run copies the folder to `backup-<old number>` inside the data folder and only then goes on. A copy from an earlier upgrade stays as `backup-<old number>-until-<time>`, so remove old ones yourself. If the copy fails, it stops and changes nothing. The file `format` holds the number of the layout.

| Layout | Since | What changed |
|---|---|---|
| 1 | before the first release | |
| 2 | first release | The folder of a route is named after what it connects, not after its place in the file. One `requests.json` for all routes. Finished work comes along; answers, waiting plans and the count of open requests start anew |

**With Compose:** write `PROOFMILL_IMAGE=<new image>` into `.env`, or `PROOFMILL_VERSION=<new version>` when the image is called `proofmill`, then `compose up -d` (`compose` is the [function below](#commands-on-compose-and-helm)). The proxies of the sandboxes follow it. **With Helm:** write the new `version` (or a full name with its tag as `image`, which wins over `version`) into `values.yaml`, not into `--set`, which the next upgrade would forget. Then `helm upgrade factory deploy/helm/proofmill -f values.yaml`. `helm upgrade` does not end a pause, and a rollback does not either. End it yourself:

```bash
kubectl patch cronjob factory -p '{"spec":{"suspend":false}}'
```

## Go back one version

1. Stop the factory.
2. If the layout did not change, start the old program and run `proofmill start`. That is all.
3. If it did change, check the copy first, with the new program: `proofmill --data data restore --check data/backup-<old number>`. It changes nothing. If it ends with an error, copy nothing back from that folder. Otherwise it prints that the audit log is valid and lists the ledger and lease files: `copy` is what a restore would bring back, and `skip` is a file that is newer in the data folder. The next step replaces those too, so look at them first. The check cannot see that records are missing at the end of the log; for that, run `audit verify` with `--data data/backup-<old number>` and the position from before.
4. Then do this **before** you start the old program. A release with layout 2 or later refuses the newer folder, but one from before the first release does not notice and works on with old state. First copy the whole data folder to another place. Then, in the data folder: move `format`, `leases.json`, `requests.json` and all `route-*` away, and copy those of them back that are in `backup-<old number>`. Keep the current `audit.jsonl`, so that no record is lost. Start the old program, and run `proofmill start`. The requests that were opened since the upgrade do not count for `open_requests` then.

**With Compose:** set `PROOFMILL_IMAGE` or `PROOFMILL_VERSION` in `.env` back to the old one, then `compose up -d`. **With Helm:** `helm rollback factory`, and put the old `version` or `image` back into `values.yaml`.

## Afterwards, in both directions

- `proofmill doctor` prints `no problems found`.
- `proofmill --seq N --hash H audit verify` with the position from before prints `valid`.
- `proofmill run` opens no second request for a ticket that has one.
- `docker ps -a --filter label=proofmill.sandbox=1` shows no old container when no job runs.

## Commands on Compose and Helm

**Compose.** Name the file and the folder of your `factory.yaml` once. Then the command and its flags go in quotes, with `--data /data`:

```bash
compose() { docker compose -f deploy/compose.yaml --project-directory <folder> "$@"; }
```

```bash
compose stop
```

```bash
compose run --rm factory 'proofmill --data /data doctor'
```

**Helm.** Pause the schedule, and go on later with `false`. The factory has stopped when the second command prints nothing:

```bash
kubectl patch cronjob factory -p '{"spec":{"suspend":true}}'
```

```bash
kubectl get pods -l app.kubernetes.io/instance=factory,app.kubernetes.io/name=proofmill --field-selector=status.phase=Running
```

A command runs as a job of its own, with the config, the volume and the rights of the factory. The words in `args` are the flags and the command. You need `kubectl` and `jq`:

```bash
kubectl create job factory-doctor --from=cronjob/factory --dry-run=client -o json | jq '.spec.template.spec.containers[0].args = ["--data", "/data", "doctor"]' | kubectl create -f -
```

```bash
kubectl logs -f job/factory-doctor
```

Delete the job before you make one with the same name again:

```bash
kubectl delete job factory-doctor
```

The panel has no service in the Compose file, where you [start it yourself](../run/README.md#self-host), and in the chart it is off by default. Do not use `plan_approval` without a panel, because that is where a person approves.

A release before the panel could set models and limits does not know `changes.yaml` in the data folder and works with `factory.yaml` alone. Before you go back to one, look at the setup page or at `doctor` and write the values that you want to keep into `factory.yaml`. Such a release also refuses a `factory.yaml` with the word `none`, `worker_...` or `check_...` in `limits`, so replace or remove them first. A release before the login with a password refuses the block `panel`, and it does not start its panel without a login server.

A release before the ways to reach a model refuses a `factory.yaml` with `model_choice.roles`, `model_choice.programs` or `limits.transcript_days`, and a `changes.yaml` with `ways`. Before you go back to one, take these lines out. It leaves the folders `transcripts/`, `live/` and `open/` in the data folder alone; remove them by hand if you do not want them.
