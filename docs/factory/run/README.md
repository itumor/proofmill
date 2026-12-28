# Running jobs: scheduler, sandbox, models, self-host

This page covers features 3, 4, 13 and 14. All settings are in `factory.yaml`.

## Scheduler

The scheduler lets many jobs run at the same time (`limits.parallel`), with one writer for each area
of a repo. Two areas overlap when one path contains the other. A job whose area is taken waits.

Leases are in `leases.json` in the data folder. Each router holds a lock file while it lives, so after
a crash the same ticket takes its lease back at once, and other tickets wait at most one minute.

The ledger (`tickets/` in the data folder of a route) remembers two things: tickets that got a final
answer, so that they are not tried again before their text changes, and finished work that is not yet
on the forge, so that a crash while publishing does not run the worker again.

`features.scheduler.on: false` lets jobs run without leases.

## Sandbox

A worker is a container (`provider: docker`) or a pod (`provider: kubernetes`). It runs as user 65532
without capabilities, with a read-only system, without mounts of the host, and with limits for memory,
processor and time. Its only way out is a proxy of its own. The sandbox has no off switch.

| Setting in `features.sandbox` | Meaning |
|---|---|
| `allow_hosts` | Names that a worker may reach: `host`, `*.host` or `host:port`. Default: none. |
| `private_ranges` | Private networks in which allowed names may be. Default: none. |
| `proxy_image` | The image of the factory. Default: `proofmill:latest`. |
| `network` | Docker: the network through which the proxy goes out. Default: `bridge`. |
| `runtime` | `default` or `gvisor`. |
| `namespace`, `context`, `kubeconfig`, `pull_secret` | Kubernetes only. |

Docker needs version 28 or later. Kubernetes needs a network plugin that enforces network policies:
the first container of each worker tests this, and the worker does not start when the test fails.

The allow list sees names, not content. A worker can send data to every host on the list, so keep the
list short.

## Models

`models.<role>` names harness, provider, model, address and key. The worker gets the address of the
model proxy and a word without meaning as key. The proxy adds the real key or signs the request,
allows only the configured model, counts tokens and cost, and refuses a call that could pass
`limits.usd_per_run`. It counts the worst case before each call, so a job may stop below its limit.

| Provider | `key` | `url` |
|---|---|---|
| `anthropic` | API key | optional |
| `openai` | API key | optional |
| `openai-compatible` | API key, if the server wants one | the address with `/v1` |
| `bedrock` | `ACCESS:SECRET` or `ACCESS:SECRET:SESSION`, or a Bedrock API key | `https://bedrock-runtime.<region>.amazonaws.com` |
| `vertex` | service account JSON, or an access token | `https://.../v1/projects/<project>/locations/<region>` |

| Setting in `features.model_choice` | Meaning |
|---|---|
| `images` | Image for each harness, for example `claude-code: registry.example.com/claude:1` |
| `prices` | USD per million tokens for each model: `input`, `output`, `cache_read`, `cache_write` |

A model of a paid provider without a known price is refused, because its limit could not work.

`make -C deploy harness` builds the images of OpenCode (MIT) and Codex (Apache-2.0). Claude Code has
commercial terms that each user accepts, so there is no recipe for it here: build your own image and
name it in `images`.

## Self-host

`make -C deploy image` builds the one image, which holds the router and the proxy.

- **One machine:** `docker compose -f deploy/compose.yaml --project-directory <folder> up -d`. The folder
  holds `factory.yaml` and `.env` with the `PROOFMILL_` variables. Set `features.sandbox.network` to
  `proofmill`. The factory gets the Docker socket, which is as strong as root on that machine.
- **Kubernetes:** `helm install factory deploy/helm/proofmill -f values.yaml`. Put the content of
  `factory.yaml` under `config`, and the variables in a Secret that `secretName` names. The service
  account can only start pods and network policies in its own namespace.

The factory calls only the trackers, forges, models and hosts in `factory.yaml`.

**Undo:** `docker compose down` or `helm uninstall` stops the factory. The volume with the audit log and
the leases stays until you remove it yourself. Afterwards check that no container or pod with the
label `proofmill.sandbox=1` is left.
