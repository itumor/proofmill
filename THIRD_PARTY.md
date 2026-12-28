# Third-party code

Sortie is the base of this repository: all files outside those named in D6 of `DECISIONS.md` are theirs, under `LICENSE` and `NOTICE`. Changes to their files: one line in `cmd/sortie/main.go`, additions to `go.mod`, `go.sum` and `.gitignore`. Its pages, release files, install scripts and GitHub workflows are moved to `docs/sortie`, `scripts/sortie` and `.github/sortie-workflows` (D21); the links to them in `AGENTS.md`, `docs/README.md`, those pages and one test follow. Licence files read on 2026-12-28 at these commits:

| Project | Commit | Licence file says | Files taken |
|---|---|---|---|
| sortie-ai/sortie | `ae6062fd7ffc42fa7cfb457545e74f23c97b4c76` | Apache-2.0. Its NOTICE covers a price table from LiteLLM (MIT) | all, with history |
| jonwiggins/optio | `9abc15e0f9ac0d08bda12936b98ca9371995e002` | MIT | none |
| runkora/kora | `d94a966aae0b5fccbf18ef9d841b6d9293ac39d3` | Apache-2.0 | none |
| kelos-dev/kelos | `8b51d589ecc4115330e14babb4f8606861824fb7` | Apache-2.0 | none |
| the-open-engine/zeroshot | `d98847b0c92f89222fad3d6e5aac58931e0eb545` | MIT | none |
| coleam00/Archon | `7bcd73a32a077fe10d15544c03050a00cd14d989` | MIT | none |
| The-PR-Agent/pr-agent | `7d2f080b63e2cd0d8f783491baac9e6b89b834e2` | MIT | none |
| kubernetes-sigs/agent-sandbox | `8aa38cbe4561a1358fa2e085eb572d3f937077af` | Apache-2.0 | none |
| open-policy-agent/conftest | `c53335ef1ee32d02301f1d5f716cd2807ae5f24d` | Apache-2.0 (short notice) | none |
| openai/symphony | `be10a1b79df723d6d7612b5651c8522704dafb2e` | Apache-2.0, with NOTICE | none |
