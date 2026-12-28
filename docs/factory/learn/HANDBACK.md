# Hand-back: Learn

## 1. Commit

Branch `claude/ws-learn-83ca95`, with `main` 983c840f merged in. Nothing is pushed. No file outside the
folders of this session changed. The code is 2849aa17; the commit after it adds only
this file.

## 2. Features

`make factory-test`: exit 0 at 2849aa17, all 12 packages with tests (`e2e` 50 s, `e2e/learn` 62 s). `python3 contracts/check.py`: `ok: 13 ports, 8 controls rejected`.

| Item | State | Command | What it shows |
|---|---|---|---|
| 9 After the merge: pipeline, HTTP | proven | `go test -run 'BrokenRelease\|HealthyRelease\|MainPipeline' ./e2e/learn` | On Gitea a broken release gets one draft revert, for merge, squash, rebase and fast-forward. A healthy one gets none. No answer is `pending` |
| 9 Argo CD | proven | `PROOFMILL_LEARN_KIND=1 go test -timeout 25m -run ArgoCDReleases ./e2e/learn` | Passed at 2849aa17 in 139 s. Two earlier runs failed on an overloaded machine: once the test took a passing `Degraded` for the end state, which is fixed, and once kind could not start its cluster. Argo CD v3.6.1 in a kind cluster of its own: a release that goes `Degraded` gets a draft revert, a healthy one none |
| 9 Terraform drift | proven for plan files | `go test -run Terraform ./factory/afterwards` | Real `tofu show -json` output of OpenTofu 1.10.7 with and without drift; an old plan is `pending`. The factory never runs Terraform itself |
| 9 Infrastructure text | proven | `go test -run Infrastructure ./e2e/learn ./factory/afterwards` | The draft asks for a new plan and a person |
| `undo <job>` | proven | `go test -run Undo ./e2e/learn` | Two repos, reverse merge order, no branch moved. Conflict, secret or occupied branch: refused, and nothing is pushed for any repo |
| 10 Memory, scripted worker | proven | `go test -run Memory ./e2e/learn` and `go test ./factory/memory` | One useful and one harmful lesson, three replays each with and without: the first stays, the second gets a removal request |
| 10 Memory, real model | UNPROVEN | none | No model key |
| External providers, all 13 ports | proven | `go test -run 'EveryPort\|ExternalPort\|ExternalWatcher' ./e2e/learn` and `go test ./factory/provider` | A job where every port is a program; 24 cases where a program refuses or breaks its contract and the job stops; exit 10 repeats with the same key |
| 17 Kit and guide | proven, with one limit | `proofmill kit check deeper_checks python3 ./todo_check.py`, see [fresh-agent](fresh-agent/README.md) | A fresh agent wrote a Python provider from the binary and the guide. It was right on five inputs that it never saw |
| 17 MCP | proven | `go test -run MCP ./e2e/learn` | A viewer only reads, an approver cannot start, and no role finds a tool to approve, merge or configure |
| Engine, stand-in | proven | `go test -run 'Engine\|AnotherFactory' ./e2e/learn ./factory/provider` | A separate program that works in its own container. A good patch opens a request. Wrong result, file outside the plan, secret, empty patch, CI change: refused, nothing on the forge |
| Engine, real Optio | UNPROVEN | none | It needs Kubernetes, Postgres, Redis and a login for a model |
| Overlay example | proven with the patch in part 5 | `go test -run Overlay ./e2e/learn` | The example loads. Eight ways to weaken the base are refused, among them `secrets: auto`. The company's freeze gate stops a job |

**Off switches.** `after_merge` and `memory`: tested in `e2e/learn`. The engine, a provider and the overlay
are off when the config does not name them. MCP runs only while somebody starts it.

**What the fresh agent could see.** One container without network, mounts or credentials, with Python,
the `proofmill` binary and the guide. This was an instruction, not a wall: the agent also had a shell on
the host, and it reports that it did not use it for anything else. After its findings the guide
changed, and no second fresh agent read the new text.

**Questions of the lead about the engine.** `exec` is added to `config.Engines` in the same `init`. The
program gets a tar copy, never the path of the clone. `Run.Result` is filled from the source again and
not from the archive that the program could write to. The patch is limited to 1 MiB of plain text: no
binary data, copies or renames. Tests in `factory/provider/engine_test.go`: `.git/config` in three
spellings, a parent folder, a write through a symbolic link, a binary bomb. A link to an outside file
arrives as a link, is never read through, and `patch.Apply` refuses it.

**Breakers.** Seven fresh agents in two rounds, with contract and code only. Found and fixed, each with a
test: a push before a late refusal, `.tfvars.json` not seen as infrastructure, a long line that stopped
the MCP server, a skipped check that counted as a pass, a lesson request that could not be repeated, a
foreign commit under our branch, a wrong probe in `kit check`, no cancel after a slow start, an escaped
secret in an answer, and four ways around the overlay rules. The fixes of round two were tested by me
and not by another Breaker.

## 3. Dependencies and reused code

None. `go.mod` did not change and no code was copied. Read only: the MIT licence of
[Optio](https://github.com/jonwiggins/optio) at 9abc15e0f9ac. Used as programs in tests: Argo CD v3.6.1
(its install manifest is downloaded by the gated test), OpenTofu 1.10.7, kind, Gitea, Alpine, Python.

## 4. Unproven, and what is missing

| What | Missing |
|---|---|
| Replays, planner and lessons with a real model | a model key; no `PROOFMILL_` variable is set on this machine |
| Drafting a lesson automatically from a job | not built: `lesson propose` takes the text from a person or an MCP client |
| Optio or another real factory as the engine | a cluster for it and a model login |
| Reverts and pipelines on GitHub and GitLab | `CommitCI` and drafts in Connect's forges. The code reads GitLab's request refs, but only Gitea was tested |
| Terraform state in a cloud | an account. Only plan files were read |
| Example pack inside a job | Judge's packs are not on `main`. Judge's loader at its branch accepts the pack; it never ran in a job |

**Known limits**

- An external program runs as the user of the factory. The clean environment stops accidents, not malice.
- The audit log takes one process at a time, so do not run `after-merge` and `run` on one data folder together.
- A lost lease of an external scheduler is recorded; the port has no way to stop the job.
- A replay judges one lesson at a time, and three runs show only a strong effect.
- `http` counts an address that refuses three times, after the time to settle, as a broken release. A broken
  network on the factory's side looks the same. The result is a draft, and a person decides.
- The contract `sandbox.start` has no ticket and `request` has no search. An external engine sees only the plan.

## 5. Changes needed in folders of others

1. **Lead, config loader:** `git apply docs/factory/learn/overlay-loader.patch`. One call in `Load`, plus
   `overlay.go` and its tests. `TestTheOverlayExample` applies it to a copy until it is there, and uses the
   tree afterwards. No schema change is needed.
2. **Lead, contract errors:** `git apply docs/factory/learn/hide-literal-secrets.patch`. Today a literal token
   in `factory.yaml` is refused, and the error prints it.
3. **Connect:** honour `OpenIn.Draft` (GitHub needs `draft: true`; my titles already carry `WIP: ` or
   `Draft: `), and add `CommitCI(ctx, repo, commit) (state, url string, err error)`.
4. **Lead, docs:** `CHANGELOG.md` and `STATUS.md` need the new commands `after-merge`, `undo`, `lesson`, `kit`,
   `mcp` and `audit-mirror`. Text: [README.md](README.md).
5. **Owner of `factory/sandbox`:** a container can outlive its job. In one of three full runs, under heavy load,
   `TestSkeleton/a_stuck_worker_is_stopped` failed with "the container is still there". From reading
   `docker.go`: when the time limit ends before `docker run` has made the container, `remove` finds
   nothing, and the container appears afterwards. I did not prove that order. A fix would be `docker create`
   first and then `docker start`, or removing again until the name stays away. The container
   `proofmill-run-a32257703b87287e` (state `Created`) is probably from that run. A run of another session at
   the same time could have made it too, so I left it.

**Assumed, without asking:** lessons live in a repo of their own, so a change to the code cannot add one. A
lesson that makes no difference is proposed for removal. An overlay can extend one file only. `undo` leaves
requests that are not merged alone and says so.
