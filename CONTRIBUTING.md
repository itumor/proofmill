# Contributing

Thank you for helping. Small changes with a test are the easiest to take.

## Where things are

| Folder | What |
|---|---|
| `factory/` | the factory. `ports` has one interface for each exchangeable part, `router` uses them, the other folders implement them |
| `contracts/` | the same interfaces as JSON for programs in other languages |
| `packs/` | checks and prompts for each kind of repo |
| `changelog.d/` | the changelog entries since the last release, one file for each change |
| `e2e/` | proofs against real containers |
| `internal/`, `cmd/sortie`, `web/`, `tools/` | Sortie. Send changes there [to that project](https://github.com/sortie-ai/sortie) first, so that later merges stay easy |
| `DECISIONS.md` | why things are as they are. Read it before you change one of them |

## Rules

1. **A proof needs a control.** A test for a protection also shows that the attack works without it. Look at the effect on the forge, the tracker or the network, not at the factory's own log.
2. **A new port method, setting or file format** comes with its contract, its schema and its description. `docs/factory/config.md` is generated.
3. **A new dependency** is the last choice. Name it in `DEPENDENCIES.md` with version, licence and reason. Copied code goes into `THIRD_PARTY.md` and must be MIT, Apache-2.0, BSD or ISC.
4. **No command that destroys:** no force push, no recursive delete of what a user made, no `apply` or `destroy`.
5. **No secrets and no real names** in tests, examples and logs.
6. **Shortcuts are fine** when a comment that starts with `ponytail:` names the limit.
7. **A change that a user can notice** adds its own file in `changelog.d/`, and no line in `CHANGELOG.md`. [How to write one](changelog.d/README.md).

## Test

```bash
make factory-test
```

needs Go, git and Docker and takes about ten minutes. It leaves nothing behind.

```bash
python3 contracts/check.py
```

checks the contracts, the examples and the generated reference. It needs the Python packages `jsonschema` and `PyYAML`.

Each operator page below `docs/factory` names the heavier tests of its part. Some of Sortie's own tests fail on macOS; `make test` passes on Linux.

## Send a change

Sign off each commit (`git commit -s`): with that you state the [Developer Certificate of Origin](https://developercertificate.org/). Contributions are under Apache-2.0. Say in the request what changes, how you proved it, and how to undo it.
