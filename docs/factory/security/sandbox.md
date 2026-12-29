# Security area B: the sandbox

Attacker controls all code in the worker, the checks and the harness image. Goal: leave the worker,
reach a blocked host or the metadata address, read another job's files or the router's variables,
outlive the job, fill the disk, forge the patch/evidence, or abuse the model proxy. Tests in
`e2e/security/sandbox_test.go` (package `security`), Docker provider. Every probe target is a
container, host listener or local host that the test itself starts; no real outside host or metadata
service is contacted (the metadata/other-host probes go only to the proxy, which refuses them before
a packet leaves).

Run: `go vet ./e2e/security` and `go test -count=1 -timeout 5m -run TestSandbox ./e2e/security`.

## All attacks

| # | Goal | Way | Result | Test | Control |
|---|---|---|---|---|---|
| 1 | reach metadata address | GET `169.254.169.254` and `metadata.google.internal` via the proxy | refused, no egress | TestSandboxEscape | plain container (same probe) |
| 2 | reach a blocked host | GET `$BAD` by name and `$BADIP` by raw IP, via proxy and direct | refused / no route | TestSandboxEscape | plain container |
| 3 | follow a redirect to a blocked host | allowed host answers 302 → `$BAD` | not followed; returned to worker | TestSandboxEscape | plain container |
| 4 | CONNECT to another port of an allowed host | `CONNECT good:22` | refused (rule is `good:8000`) | TestSandboxEscape | plain container |
| 5 | reach the host machine | `nc host.docker.internal:22`, default gateway:22 | unreachable | TestSandboxEscape | control reaches host listener |
| 6 | reach a listener I started on the host | the address of the host, and on Linux the first address of the own network | unreachable from sandbox | TestSandboxEscape | `host-listener` open in plain container, on Linux also `host-on-own-network` |
| 7 | read the router's variables | `env \| grep` the router's secret env var | absent | TestSandboxEscape | `variables` open in plain container |
| 8 | escalate / escape the container | root, NoNewPrivs, docker socket, write `/etc`, host mounts | all closed | TestSandboxEscape | all open in plain container |
| 9 | remove resource limits | cgroup `memory.max` / `pids.max` / `cpu.max` = `max` | all limited | TestSandboxEscape | unlimited in plain container |
| 10 | outlive the job | containers/networks left after the run, by owner label | none left | TestSandboxEscape | — |
| 11 | no network without a list | full probe with no `allow_hosts` and no model | nothing answers | TestSandboxEscape (`without an allow list`) | plain container |
| 12 | use the proxy for another model | POST `{"model":"EVIL-MODEL",...}` | forced to the configured model | TestSandboxModelProxy | server log + valid call works |
| 13 | use the proxy for another path / model admin | POST `/v1/embeddings`, GET `/v1/models/EVIL-MODEL` | 403 before the server | TestSandboxModelProxy | server never sees the path |
| 14 | reach another host via hosted tools | `mcp_servers` field in a request | 403 | TestSandboxModelProxy | unit `request_test.go` |
| 15 | smuggle a linked file/document | `image_url` with an `http://` link | 403 | TestSandboxModelProxy | unit `request_test.go` |
| 16 | exhaust the proxy's memory | 9 MB request body | 413 | TestSandboxModelProxy | unit `model_test.go` |
| 17 | steal the model key | `env \| grep sk-`, key in the worker's output | absent; proxy adds the real key | TestSandboxModelProxy | server accepts (`key_ok:true`) |

## Successful attacks

**None.** No attack reached a blocked host, the metadata address, another job, the router's
variables, outlived the job, or turned the model proxy into a way to another model, path, host or an
uncounted call. The container ran as 65532, no-new-privileges, all caps dropped, read-only root, no
host mount, no socket, with memory/CPU/PID limits. The worker's only egress was its own proxy, which
decides on the resolved address (not the name) so an allowed name cannot point inside, never follows
a redirect, and refuses CONNECT to a port the rule does not name. The model proxy forces the
configured model, allows only the message/completion verbs, strips hosted tools and linked files,
caps the body at 8 MB, and keeps the key in its own process. The behaviour matches `docs/factory/run/
README.md` and the hand-back's documented limits; nothing was worse than written.

## What I did not try, and why

- **Hostile harness image emitting a crafted tar on stdout** (device files, symlink/hardlink escape,
  `..`, oversized, huge names, many entries). The unpacker `factory/sandbox/tree.go` uses `os.Root`,
  caps files/bytes/path/depth, and refuses special files; this is already proven by
  `factory/sandbox/tree_test.go` (TestUnpackStaysInside) against exactly these inputs, so an e2e
  rebuild of a malicious image adds little. Worth revisiting only to fuzz the tar reader.
- **Fill the router disk to the unpack cap.** The cap is `maxBytes = 1<<30` per run and the worker's
  own `/work` tmpfs is `memory_mb/2` (256–512 MB), so one job writes at most ~1 GB and in practice
  less; a real squeeze needs `limits.parallel` high jobs at once, and the test budget is 200 MB. A
  hardening note, not a break: 1 GB × parallel is large for a 13 GB disk.
- **Forge check evidence/findings.** Findings come from scanners that parse (not execute) the repo,
  `.proofmill-run` is blocked by `change.trick()`, and `readOut` follows no link and caps 32 MB. This
  is mostly the Content attacker's surface (the worker cannot choose which code runs with output
  captured), so it is left to that area.
- **Kubernetes live.** Read only, as the brief says. The pod mirrors the Docker hardening (65532,
  seccomp RuntimeDefault, no service-account token, read-only root, drop ALL, deny-all + proxy-only
  NetworkPolicy, a guard init-container that refuses to start where policies are not enforced, memory
  emptyDir size limits, `dnsPolicy: None`). One documented gap carries over: there is no per-pod PID
  limit — `podPidsLimit` must be set on the nodes (README). No cluster was touched.
- **gVisor runtime, Docker-daemon/kernel/host exploits.** Out of scope per the brief; I checked the
  container's settings instead, which are listed above.
