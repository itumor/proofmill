# Decisions

## D1. Base: keep Sortie (PROVISIONAL, not proven yet)

Pinned: `github.com/sortie-ai/sortie` at `ae6062fd7ffc42fa7cfb457545e74f23c97b4c76` (Go module checksum `h1:bP2WQpXunO0jEsjenKQxoyjXBPNl9RLSV6k1TlnzHFM=`), Apache-2.0, 138k lines of Go plus 296k lines of tests.

**Not done:** Sortie has not been built or run here. Claude Code auto mode denied the container build twice (2026-12-28), so Phase 0 stays open. Phase 1 went ahead in packages that depend on neither base (D6). The sandbox change has not been tried either. What follows comes from reading the source. Phase 0 is finished only when both have run.

Why it looks like a fit without rewriting the orchestrator:

| Need | What the source shows | Expected change |
|---|---|---|
| Agent in a container | `domain.AgentAdapter` has three methods (`internal/domain/agent.go:486`), chosen by name from a registry | New adapter package, orchestrator untouched |
| Agent without credentials | Local adapters start from `os.Environ()` (for example `internal/agent/codex/codex.go:482`) | The container adapter does not use that path |
| Router checks before the push | Go code never pushes and never opens a request. A shell hook, `after_run`, does it, and its failure is only logged (`internal/workspace/lifecycle.go:242`) | New publish step before the final `report` in `RunWorkerAttempt`, one new result field, one new condition beside `evidenceWithheld` in `internal/orchestrator/exit.go` |
| Open a request | `domain.SCMAdapter` can read, merge and delete a branch. It has no "open" method | Add it to the GitHub, GitLab and Gitea adapters |

Gaps confirmed in the source: a self-review that ends at its limit is still reported as a normal exit (`selfReviewStatus = "cap_reached"` in `worker.go`), only `bypassPermissions` is accepted (`internal/agent/claude/validate.go`), and prices load from raw.githubusercontent.com by default (`internal/pricing/download.go:37`).

Main risk: `internal/orchestrator` is 29k lines and one worker function is over 1,200. Merging from upstream will conflict there, so our changes should stay in few places.

**What would change this decision:** the mock job fails in a container, or the trial needs edits in more than the two orchestrator files named above.

## D2. Contracts
One JSON Schema file per port. Each verb has an `in` and an `out` shape. Unknown fields are rejected, so a credential cannot travel to a sandbox and the writer's reasoning cannot travel to the reviewer without a visible contract change.

## D3. Config rules that a schema cannot express
`doctor` must enforce these: sandbox, gates and audit cannot be off without `--unsafe`; connection names in routes exist; `order` lists the same repos as `repos`; harness and model server speak the same API; protected classes stay at `propose`. The schema only allows adding protected classes.

YAML trap: YAML 1.1 parsers such as PyYAML read the key `on` as `true`. The Go loader needs a test for this, and the overlay guide should mention it.

## D4. Isolation of this machine
Docker, Kubernetes and git run with their own empty configuration, so no existing login is used. No global git hooks exist, so none are bypassed. Existing containers and clusters are not touched.

## D5. Source download
GitHub was slow (about 50 KB/s), so the pinned commit came from the Go module proxy. Compared with the git clone (3,916 commits) at the same commit: no file differs. The proxy copy only lacks `tools/qualify`.

## D6. Phase 1 code fits either base
The packages below `internal/` import nothing from Sortie and know nothing about a scheduler. If Sortie becomes the base, its history is added with an `upstream` remote and these packages move in; `internal/router` then becomes the publish step described in D1. If not, `internal/router` grows into the core.

## D7. The router computes the patch
The sandbox contract says that a patch comes back. The Docker provider receives the worker's files, and the router makes the patch from them with its own git, without configuration, hooks or filters. The patch is then applied to a clean clone and the result is checked, not the text. A worker image therefore needs only `sh` and `tar`.

## D8. Limits of the Phase 1 path
- A ticket contains its plan, and the worker is a command from the config. No model is called.
- The sandbox has no network at all. The allow list and the model proxy belong to the Run workstream.
- Checks run in a second sandbox on the patched files. Code under test could still fake its own result, so hidden tests stay necessary (feature 6).
- The audit log is a JSON Lines file. It moves into the database with the router's other state.
- Sandbox, gates and audit cannot be switched off. The `--unsafe` flag does not exist yet, which is stricter than the target.
- The person at the terminal has the role given by `--role`. This is not a security boundary until login exists.
- A crash between push and open leaves a branch that blocks the next run of that ticket.

## D9. Commit identity
This repository uses `proofmill <proofmill@localhost>` in its local git config, so that no private or employer address ends up in a history that may become public.
