# Upgrade and rollback

A release is one program (or image) and one data folder. The data folder holds the audit log, the leases and the finished work that has no request yet. Nothing else has to be saved: tickets, plans in tickets, requests and code are in your tracker and forge.

## Before

1. Read the part of the new version in `CHANGELOG.md`. "Changed" and "Removed" are what can surprise you.
2. Store the position of the log somewhere else:

```bash
proofmill audit checkpoint
```

3. Stop the factory. A running job ends, and the next run starts it again.

## Upgrade

1. Put the new program or image in place. Keep the old one.
2. Check the config with the new one. This changes nothing:

```bash
proofmill doctor
```

3. Start it.

When a release needs another layout of the data folder, its first run copies the folder to `backup-<old number>` inside the data folder and only then goes on. If the copy fails, it stops and changes nothing. The file `format` holds the number of the layout.

| Layout | Since | What changed |
|---|---|---|
| 1 | before the first release | |
| 2 | first release | The folder of a route is named after what it connects, not after its place in the file. One `requests.json` for all routes |

**With Compose:** set `PROOFMILL_IMAGE` to the new tag, then `docker compose up -d`. **With Helm:** `helm upgrade factory deploy/helm/proofmill -f values.yaml --set image=<new image>`.

## Go back one version

1. Stop the factory.
2. If the layout did not change, start the old program. That is all.
3. If it did change, the old program says that a newer release wrote the folder. Then, in the data folder: move `format`, `leases.json`, `requests.json` and all `route-*` away, and copy those of them back that are in `backup-<old number>`. Keep the current `audit.jsonl`, so that no record is lost. Start the old program.

**With Compose:** set `PROOFMILL_IMAGE` to the old tag. **With Helm:** `helm rollback factory`.

## Afterwards, in both directions

- `proofmill doctor` prints `no problems found`.
- `proofmill --seq N --hash H audit verify` with the position from before prints `valid`.
- `proofmill run` opens no second request for a ticket that has one.
- `docker ps -a --filter label=proofmill.sandbox=1` shows no old container when no job runs.
