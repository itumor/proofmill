# After the merge, memory and your own extensions

## Watch a release and undo it

```yaml
features:
  after_merge:
    on: true
    settle_minutes: 10                # a good answer counts only after this time, default 10
    argocd_token: "env:ARGOCD_TOKEN"  # only for argocd; a token with read access is enough
    targets:
      team/shop:
        - { kind: pipeline, ref: main }
        - { kind: http, ref: "https://shop.example.com/healthz" }
        - { kind: argocd, ref: "https://argocd.example.com/api/v1/applications/shop" }
        - { kind: terraform_state, ref: "./plans/shop.json" }
```

`proofmill after-merge` looks at every merged job once and ends. Run it from a timer.

| Answer | What happens |
|---|---|
| healthy | nothing |
| pending: no pipeline result yet, old plan, forge or Argo CD away | nothing; the next run asks again |
| broken: also an `http` address that three times does not answer with a 2xx status | a **draft** request that reverts the merge, with the reason in it |

- The factory never merges the revert. For Terraform files the draft says that a revert of the code
  changes no real resource by itself, and that a new plan and a person are needed.
- `terraform_state` reads a file or address with the output of `terraform show -json <plan>` or
  `tofu show -json <plan>`. Your pipeline makes the plan after the merge. The factory does not run
  Terraform here and needs no cloud login.
- `argocd` with a release in another repo: set `settle_minutes` longer than Argo CD needs to notice it.

`proofmill undo <job>` drafts the same reverts because you ask, for every repo of the job and in
reverse merge order. If one of them cannot be reverted, for example because a later change touched the
same lines, nothing is pushed for any. It never forces a push and never moves a branch that exists.
The class of the job loses its right to merge alone at once. For a planned exercise, use
`proofmill undo --practised <job>`, which counts as the practised revert instead.

## Memory

```yaml
features:
  memory: { on: true, repo: team/lessons }   # on the same forge as the code
```

A lesson is a file in that repo: `lessons/<owner>/<repo>/<name>.md`, at most 4 KiB, at most 20 for one
repo. Only a file that a person merged to the default branch is ever used.

```
proofmill lesson propose <job> <repo> <file>    a request that adds the lesson and its replay
proofmill lesson replay <repo> [lesson.md]      does it help? three runs with it and three without
```

A replay repeats the job of the lesson from the same base commit. The lesson stays only when more runs
pass with it than without it, and most runs with it pass. Otherwise, also when it makes no
difference, the command drafts a request that removes it, and a person decides. Three runs show a
clear effect only.

A lesson from a ticket or a repo is hostile text until somebody has read it. Read it like code.

## Add a provider, a pack or an engine

`proofmill kit guide` prints the whole guide ([source](../../../factory/provider/guide.md)).

Another factory can write the change. It is a provider of the port `sandbox`:

```yaml
routes:
  - engine: "exec:./other-factory"
features:
  sandbox: { on: true, engine: { timeout_s: 1800, env: { OTHER_TOKEN: "env:OTHER_TOKEN" } } }
```

It gets the source, the plan and the limits, and gives back a patch. The patch passes the same path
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

No role gets a tool that approves, merges or changes the config. Every call is in the audit log.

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
kubectl and about 3 GB of memory. [fresh-agent](fresh-agent/README.md) records how an agent without
any knowledge of this repo added a provider.
