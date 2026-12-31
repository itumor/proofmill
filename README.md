# Proofmill

A software factory that you run yourself. It takes tickets from your tracker, lets a coding agent write each change in a sealed container, proves the change with checks that the agent cannot touch, and opens a pull or merge request. A person merges.

- **Any tracker with any forge:** Jira Cloud and Data Center, GitHub, GitLab, Gitea and Linear; GitHub, GitLab and Gitea for the code, also on your own servers.
- **Any model:** Anthropic, OpenAI, Bedrock, Vertex, or a local server that speaks the OpenAI API. OpenCode, Codex or Claude Code drive it.
- **One program, one file of settings, no other service.** It calls only what you configure, and it works without the internet. One command that you run yourself, `upgrades --latest`, asks the public list of Go modules.

What the agent gets is a copy of the source and the plan. It gets no token, no key and no way out except to its model. The factory makes the patch itself, compares it with the plan, looks for secrets, runs the tests in their original version, lets a second model review, and writes everything into a log in which a later change is visible.

## Try it in ten minutes

You need curl, make, git 2.41 or later, [Go](https://go.dev/dl/) 1.21 or later, which fetches the right version by itself, and Docker 28 or later that your user may start without `sudo`. The first start downloads Go modules and two images; after that nothing needs the internet. No account and no model key: a small script plays the agent, and the forge runs on your machine. The review by a second model needs a model, so it is skipped here. Everything else is real.

**1. Build it.**

```bash
git clone https://github.com/itumor/proofmill.git proofmill && cd proofmill
```

```bash
make factory
```

**2. Start a forge with one repo and two tickets.** It listens on `127.0.0.1:3080`; set `PROOFMILL_QUICKSTART_PORT` for another port.

```bash
eval "$(sh examples/quickstart/start.sh)"
```

This sets `DEMO`, a new temporary folder with a `factory.yaml`, and a token for this forge. Both live only in this shell, so stay in it for the next steps. It prints where the tickets are and how to log in.

**3. Check the setup.** The last line has to be `no problems found`.

```bash
bin/proofmill --config "$DEMO/factory.yaml" --data "$DEMO/data" doctor
```

**4. Let the factory work.** This takes up to half a minute.

```bash
bin/proofmill --config "$DEMO/factory.yaml" --data "$DEMO/data" run
```

You should see two results, and at the end `1 of 2 runs did not reach a request`. That is right:

| Ticket | Result | Why |
|---|---|---|
| `factory-shop-1`, "3 times 4 gives 7" | `opened`, with the address of the request | The change stayed in the plan, and the test that failed before passes now. |
| `factory-shop-2`, "A worker that goes too far" | `refused`: `"test.sh" is outside the plan` | The agent also changed the test. Nothing was pushed. |

Open the address of the request. It holds the plan, the evidence and the number of its record in the log.

**5. See it in the panel.** The command prints a link that works once. The first page shows both tickets, how far each came, and what a person has to do now. Ctrl+C ends it. When port 8470 is in use, add `--listen 127.0.0.1:8471`.

```bash
bin/proofmill --config "$DEMO/factory.yaml" --data "$DEMO/data" panel --local
```

**6. Check the log.** `audit checkpoint` prints a position. Give it to `audit verify` later, and any change before it is found.

```bash
bin/proofmill --data "$DEMO/data" audit checkpoint
```

```bash
bin/proofmill --data "$DEMO/data" $(bin/proofmill --data "$DEMO/data" audit checkpoint) audit verify
```

The second command prints `valid`. In real use, store the position on another machine.

**7. Clean up.**

```bash
sh examples/quickstart/stop.sh
```

## Without a build (draft)

**No release exists yet.** There is no public image and no signed file, so the commands below do not work today: [build it](#try-it-in-ten-minutes) instead. This is a draft of the way that the first release will open. `<registry>` and `<version>` are placeholders, because the owner of the project has not decided the address, the version and the signing key.

You still need a copy of this repo at the tag of the release, for the Compose file and the chart, and the image of a [model harness](docs/factory/run/README.md#models), which is not published.

**On one machine,** write the image into the file `.env` beside your `factory.yaml`:

```bash
PROOFMILL_IMAGE=<registry>/proofmill:<version>
```

On Linux it also needs `PROOFMILL_DOCKER_GID=<number>`. The command `stat -c %g /var/run/docker.sock` prints that number.

```bash
docker compose -f deploy/compose.yaml --project-directory <folder> up -d
```

**The program alone,** without a container for the factory itself: take `proofmill_<version>_<system>_<processor>`, `SHA256SUMS` and `SHA256SUMS.sig` from the release, [check the signature](docs/factory/guides/publish.md#3-build-the-release), and install it. It still starts its sandboxes with Docker, so it needs the image above as well.

```bash
sudo install -m 755 proofmill_<version>_<system>_<processor> /usr/local/bin/proofmill
```

For an image that you built or loaded under the name `proofmill`, `PROOFMILL_VERSION=<version>` alone is enough.

**In Kubernetes,** write it into `values.yaml`:

```yaml
image: <registry>/proofmill
version: "<version>"
config: # the content of your factory.yaml
  version: 1
  # connections, routes, features ...
```

```bash
helm install factory deploy/helm/proofmill -f values.yaml
```

[Self-host](docs/factory/run/README.md#self-host) has the other settings of both. How the signature of a release is checked is in [What publishing would do](docs/factory/guides/publish.md#3-build-the-release).

## Use it for real

The guides call the program `proofmill`. Put it on your path, in the folder of this repo and after `make factory`:

```bash
sudo install -m 755 bin/proofmill /usr/local/bin/proofmill
```

`proofmill version` says which one you have. Four words come back in every guide: the **router** is the part that takes tickets and starts jobs, a **harness** is the coding agent that drives a model (OpenCode, Codex, Claude Code), a **pack** is a set of checks for one language or tool, and **`doctor`** is the command that checks your settings.

1. Pick the guide for your place: [GitHub](docs/factory/guides/github.md), [GitLab](docs/factory/guides/gitlab.md), [Jira](docs/factory/guides/jira.md), or [a network without internet](docs/factory/guides/air-gapped.md).
2. Write `factory.yaml` by hand, or let `proofmill panel --local` [ask for the first project and write it](docs/factory/govern/README.md#the-first-start). In its form, choose OpenCode or Codex: `make -C deploy image harness` builds the images for them. Claude Code needs [an image of your own](docs/factory/run/README.md#models).
3. Run it for good [on one machine or in Kubernetes](docs/factory/run/README.md#self-host).
4. Give people the [web panel](docs/factory/govern/README.md#web-panel): all jobs, approvals, cost and the log. `make ui-demo` shows it with sample jobs.

Start with the level `propose`, where a person merges everything. That is the default.

| I want to | Read |
|---|---|
| look up a setting | [Reference](docs/factory/config.md), generated from the schema |
| know what is checked, or add a check | [Plans, tests, review and checks](docs/factory/judge/README.md) |
| let it merge simple changes alone | [Autonomy](docs/factory/govern/README.md#autonomy) |
| let it do everything alone, keep it running, or stop it | [Auto mode](docs/factory/guides/auto-mode.md) |
| let a project run without people as long as its results are good | [Dark](docs/factory/guides/dark.md) |
| see whether it works: merged, still good, cost, where jobs stop | [Results](docs/factory/learn/README.md#see-whether-the-factory-works) |
| watch releases, undo a job, keep lessons | [After the merge](docs/factory/learn/README.md) |
| let a model of OpenAI review or write, with Codex | [Codex with a model of OpenAI](docs/factory/guides/codex.md) |
| connect my own tool or model harness | [Provider guide](factory/provider/guide.md) |
| keep company rules in a private repo | [Example of an overlay](examples/overlay-company/README.md) |
| upgrade, or go back | [Upgrade and rollback](docs/factory/guides/upgrade.md) |
| let the factory update itself | [Self-update](docs/factory/guides/self-update.md) |
| see what the model did in a job | [Look at a job in Claude Code](docs/factory/guides/open.md) |
| know what is proven and what is not | [Status](STATUS.md) |
| report a security problem | [Security](SECURITY.md) |
| change the code | [Contributing](CONTRIBUTING.md) |

## Turn it off, take it back

- `proofmill stop` stops the factory: no job starts and nothing merges until `proofmill start`. Run it in the folder of the factory, or name its data folder with `--data <folder>/data`. In another folder it stops nothing, and it still says that it did.
- `proofmill undo <job>` drafts requests that revert a merged job. The job has the key of its ticket, such as `KAN-7`; `run` prints it as `ticket`. A person merges the revert.
- `features.<name>.on: false` switches a feature off. Sandbox, gates and audit also need the start flag `--unsafe`, and every page and report then says so.
- The factory never force-pushes, never deletes a branch and never applies infrastructure.

## Limits you should know

- It runs on Linux and macOS, not on Windows. One router works with one data folder.
- With Docker, the router needs the Docker socket, which is as strong as root on that machine. Give it a machine of its own, or use Kubernetes.
- The rules that find dangerous changes read text. They help the person who merges and do not replace them.
- Nobody has measured yet how many real tickets a real model solves with it. See [Status](STATUS.md).

## Licence and origin

Apache-2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE). Proofmill stands on [Sortie](https://github.com/sortie-ai/sortie) (Apache-2.0), which schedules and starts the jobs; its own documents are in [docs/sortie](docs/sortie/README.md). Proofmill is not made or endorsed by the Sortie project. Everything else that it uses is in [THIRD_PARTY.md](THIRD_PARTY.md) and [DEPENDENCIES.md](DEPENDENCIES.md), and the licence texts of what is inside the program are in [THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt).
