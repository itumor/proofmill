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

| The ticket stays as it is when | What happens next |
|---|---|
| a request of the job is still open | the next look asks again |
| a request was closed without a merge | nothing. **Check now** in the panel asks again, for a request that was opened again |
| the plan names a repo that has no request | nothing |
| somebody changed its title or text, moved it, closed it, or opened it again after the merge | it is left alone for good; the log says why (`ticket.kept`) |
| somebody gave it to the factory again after the merge | the same |
| its address is not the one that the job was made for | the same |
| the tracker refuses | the job is not touched; the page of the job shows the reason, and the next look tries again (`ticket.failed`) |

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
  if the ticket is still in "review" and nobody changed it. Set `close_ticket: false` before the update
  if you do not want that.
- Without the audit log (`features.audit`) nothing is followed and no ticket is closed.
- `doctor` finds a status for "done" that the Jira project or the Linear team does not have. It does not
  see whether the workflow of Jira allows the step from "review" to it, or whether the token may write.
- Linear is not asked who opened a ticket again. There any other status than "review" counts as moved.
- Gitea does not say whether a draft has a conflict. The panel shows the conflict once the draft mark is gone.
- Tickets in files have nothing to close.
- A program of your own that serves as the forge has to answer `state` for all this. Without it `run` and
  `after-merge` print a line that starts with `requests:` and work as before.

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

`proofmill after-merge` looks at every merged job once and ends. Run it from a timer. `proofmill
after-merge <job>` looks at one job.

A job has the name that `run` prints as `ticket`. For a tracker with numbers that is project and number,
such as `factory-shop-1` for issue 1 of `factory/shop`. Every command here needs that name. With the
number alone it stops and says which job you may mean.

| Answer | What happens |
|---|---|
| healthy, and `settle_minutes` are over | the watch of this job ends for good |
| pending: no pipeline result yet, old plan, forge or Argo CD away | nothing; the next run asks again |
| broken: the pipeline failed | at once a **draft** request that reverts the merge, with the reason in it |
| broken: three tries at an `http` address without a 2xx status, a degraded or failed Argo CD application, a plan with errors or changes | the same draft, but only when it is still so after `settle_minutes` |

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
- `argocd` with a release in another repo: set `settle_minutes` longer than Argo CD needs to notice it.

`proofmill undo <job>` drafts the same reverts because you ask, for every repo of the job and in
reverse merge order. If one of them cannot be reverted, for example because a later change touched the
same lines, nothing is pushed for any. A repo whose request is not merged, or whose revert a person
already merged or closed, is left out, and the output says why. It never forces a push and never moves
a branch that exists. As soon as a draft is open, the class of the job loses its right to merge alone.
For a planned exercise, use `proofmill undo --practised <job>`, which counts as the practised revert
instead.

## Memory

```yaml
features:
  memory: { on: true, repo: team/lessons }   # on the same forge as the code
```

A lesson is a file in that repo: `lessons/<owner>/<repo>/<name>.md`, at most 4 KiB, at most 20 for one
repo. Only a file that a person merged to the default branch is ever used. Without `repo` there are no
lessons. The job may be one that was refused: then no request of it exists, and its lesson matters most.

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
