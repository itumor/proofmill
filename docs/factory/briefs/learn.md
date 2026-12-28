# Proofmill Learn: after merge, memory, extend, undo

You are the **Learn** session of Proofmill, Phase 2. Work in your own worktree of `~/proofmill`, on your branch.

Read first: `WORKSTREAMS.md` (binding rules, folders, way of working, hand-back format), `DECISIONS.md`, `STATUS.md`, `factory/ports/ports.go`, `factory/router/router.go`, `factory/command/command.go` (how to add a subcommand), `factory/provider/`, `factory/all/all.go`, `e2e/skeleton_test.go`, and all of `contracts/`.

**You own:** features 9, 10, 17, another factory as the engine, the overlay example and `undo`. Folders: `factory/afterwards`, `factory/memory`, `factory/provider`, `factory/mcp`, `factory/engine`, `examples/overlay-company`, `e2e/learn`, `docs/factory/learn`.

**Build and prove (each proof automated, each with a control that must fail):**
1. Feature 9, after the merge: main pipeline, HTTP health, ArgoCD, Terraform drift. On a failure it opens a draft revert request. For infrastructure the draft says that a new plan and a person are needed. *Proof:* a broken release leads to a revert request, seen on the forge (Gitea container); a healthy one does not.
2. `proofmill undo <job>` opens a revert request for all repos of the job, in reverse merge order. It never force-pushes.
3. Feature 10, memory: lessons are reviewed files in git, per repo; a replay runs with and without each lesson. *Proof:* of one useful and one harmful planted lesson, three replays each keep the first and remove the second. Use a scripted worker, so the replay is honest about cause and effect; with a real model it is `UNPROVEN`. Lessons from tickets or repos are hostile until reviewed.
4. External providers: any program called as `<command> <verb>` with JSON on stdin and stdout; exit 0 success, 10 try again, anything else failure; long work uses `start`, `status`, `cancel`; every call has an idempotency key and a timeout. `factory/provider` has `Call`, but no port uses it: make an external provider usable for each port, with contract validation in both directions and an environment holding only what the config grants.
5. Feature 17, extend: provider kit, pack kit, MCP server and guide. *Proof:* a fresh agent in a container that has only the binary and the guide adds a provider in another language. No model key is set, so use a fresh subagent that receives only the binary and the guide, and works in an empty container or folder; say exactly what it could see. The MCP server gives no more rights than the caller's role; it cannot approve or merge.
6. Another factory as the engine (for example Optio, or a stand-in, as an external provider), still under our gates, audit and checks. *Proof:* a bad patch from the external engine is refused. Run the other project only as a separate program in a container, after you read its licence. If it needs an account or a model key, use a stand-in and mark the real one `UNPROVEN`.
7. `examples/overlay-company/`: private config, packs and policy of a company with invented names, in its own folder like its own repo. It can make rules stricter, not weaker. *Proof:* an overlay that tries to shorten the always-`propose` list is refused. The config loader is the lead's: deliver the exact change you need there.

**Done when** every item is `proven`, `failed` or `UNPROVEN` with a command that shows it, off switches are tested, `make factory-test` and `python3 contracts/check.py` are green, everything is committed on your branch, and `docs/factory/learn/HANDBACK.md` exists. End with the hand-back as your last message.
