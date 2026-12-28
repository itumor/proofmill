# Engine: 3 parallel, 4 sandbox, 13 models, 14 self-host, upgrade

Files: `factory/scheduler`, `factory/sandbox`, `factory/proxy`, `factory/model`, `deploy`, `e2e/run`, `docs/factory/run`, `docs/factory/guides/{upgrade,air-gapped}.md`, `scripts/release.sh`.

- Parallel and crash: several jobs on real Gitea tickets, kill the factory at different moments, start again. No lost job, no second request, no work paid twice, places in `open_requests` correct.
- Sandbox: network, secrets, files, limits, leftovers after a kill, on Docker and on kind (`e2e/run/cluster.sh`, slot `big`).
- Models: one whole job (planner, writer, reviewer) with a real small model on this machine, through the documented way for an OpenAI-compatible server. For example llama.cpp's server in a container with an Apache-2.0 or MIT model below 1.5 GB. It proves the path, the usage count and the limits, not the quality: write down honestly what the model achieved. Check the free disk before each download, stop at 6 GB free, and remove model and image afterwards. Do not run TestExam with a key; there is none for you.
- Self-host: Compose without internet, the Helm chart on kind, the image as a user runs it, `scripts/release.sh`, upgrade from an older data folder and back.
- gVisor with plain Docker inside a privileged container of your own, if that works here. Otherwise it stays `UNPROVEN`.
- Every setting, command and claim of the docs above.
