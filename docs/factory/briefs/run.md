# Proofmill Run: scheduler, sandbox, models, self-host

You are the **Run** session of Proofmill, Phase 2. Work in your own worktree of `~/proofmill`, on your branch.

Read first: `WORKSTREAMS.md` (binding rules, folders, way of working, hand-back format), `DECISIONS.md`, `STATUS.md`, `factory/ports/ports.go`, `factory/router/router.go`, `factory/cli/cli.go`, `factory/sandbox/`, `factory/model/`, `internal/agent/factoryjob/`, `cmd/sortie/proofmill.go`, `e2e/skeleton_test.go`, and `contracts/` for scheduler, sandbox and model. Sortie's orchestrator, store and agent adapters are in the repo: reuse them.

**You own:** features 3, 4, 13, 14, plus the model proxy and the outbound proxy. Folders: `factory/sandbox`, `factory/scheduler`, `factory/model`, `factory/proxy`, `deploy`, `e2e/run`, `docs/factory/run`.

**Build and prove (each proof automated, each with a control that must fail):**
1. Feature 3, parallel agents: a scheduler, one writer per repo area, leases that survive a crash. *Proof:* kill the router while 6 jobs are provably running, restart it, and the forge then shows exactly 6 branches and 6 requests. Known gap: a crash between push and opening the request leaves a branch that blocks the retry. Known gap: a refused ticket is never retried after an edit, because Sortie counts the earlier run in its database and `run` silently does nothing.
2. Feature 4, sandbox: Docker, and Kubernetes with optional gVisor; non-root, no host mounts, outbound allow list through the outbound proxy. *Proof, from inside the sandbox:* an allowed host answers; the metadata address, an unknown host, another job's files and the router's secrets do not. Also try DNS, IPv6, raw IPs, and redirects. This feature must be `proven` before Phase 3. For Kubernetes use your own kind cluster (`proofmill-run-...`), never the existing `onprem-lab` one and never the user's kube contexts: give kind its own kubeconfig file. If gVisor cannot run here, mark that part `UNPROVEN`.
3. Model proxy: the worker reaches the model only through it; it adds the key or signs the request (Bedrock, Vertex), reports token usage and cost, and can stop a job at its limit. The key never enters the sandbox. The Govern session builds the limits; the usage report is yours.
4. Feature 13, model choice per role: Anthropic, Bedrock, Vertex, OpenAI and a local OpenAI-compatible server; harnesses Claude Code, Codex and OpenCode. *Proof:* the same job passes with two harnesses, against a local model stub. Run harnesses only as separate programs in containers, check their licence and terms, and accept nobody's terms: if one needs that, mark it `UNPROVEN` and use another. Bedrock and Vertex signing: test against the published signing test vectors or a stub, with fake keys.
5. Feature 14, self-host: one binary, one image, Compose, a Helm chart, and no outside calls except the configured ones (note that Sortie downloads a price table by default). *Proof:* starts and finishes a job with the internet blocked and a local model stub.

No `PROOFMILL_` variables are set, so real model calls are `UNPROVEN`: name the variables to set.

**Done when** every item is `proven`, `failed` or `UNPROVEN` with a command that shows it, off switches are tested (the sandbox has none), `make factory-test` and `python3 contracts/check.py` are green, everything is committed on your branch, and `docs/factory/run/HANDBACK.md` exists. End with the hand-back as your last message.
