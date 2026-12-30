# The proof round

Goal: every feature of `STATUS.md` works end to end, shown again from zero by somebody who did not
build it. "The tests are green" is where this round starts, not its result.

Why: on GitHub, GitLab and Gitea an approved plan was never found again, although all tests were
green. The fake tickets had the same text for two names that differ in real life. Look for more
mistakes of this kind: **where does a test make life easier than the real world?**

## Rules

`WORKSTREAMS.md` holds, with these changes:

1. **Work as a user.** Build `bin/proofmill`, write a `factory.yaml` from the public docs only, and
   use real servers in containers. Prefer a tracker that numbers its tickets over ticket files.
2. **List the claims first.** Read the docs and the help of your features. Every promise, command,
   setting, limit and off switch becomes a line of your table. A claim without a line is a gap.
3. **Judge by effects**: the forge, the tracker, the network, the files, the exit code. Each proof
   needs a control that must fail. Break the code or the input on purpose and see it fail, then undo that.
4. **Second round by a fresh agent.** Give it only the docs and the binary, and the task to break it.
5. **Found a mistake?** Write the failing test first, then fix it, then look for its brothers in the
   other providers. You may change any file for that; put a change outside your folders in a commit
   of its own that starts with `core:`. Keep it small. No new features.
6. **A test that is flaky or hides something is a mistake too.** Do not skip, loosen or delete a test
   to get green.
7. **Heavy tests wait for a slot**: `scripts/slot.sh docker CMD` for tests with several containers,
   `scripts/slot.sh big CMD` for kind and GitLab. Run them in the background. Clean up your own
   containers, volumes, clusters and temporary folders right after. Never prune: other work lives here.
8. **Say what is not proven**, and why. An honest gap is worth more than a green line. Nobody can
   answer questions tonight: choose, write the choice down, go on.
9. Use subagents: cheap ones for reading, running and listing, a fresh one as the attacker. Check
   what they report yourself.

10. The kind cluster `onprem-lab`, its context, and containers that you did not start belong to other
    work. Do not touch them.

## Scan a whole repo: `scan`

The checks of a job look at one change. `proofmill scan DIR` runs the `go vet ./...` step of the Go pack over every Go module in `DIR` and prints each finding with its file and line. It changes no code, writes no file in `DIR`, starts no job and needs no `factory.yaml`.

```text
$ proofmill scan ~/src/shop
tools/report.go:6: fmt.Printf format %d has arg "x" of wrong type string
proofmill: go vet findings: 1
```

- The exit code is 0 only when `go vet` ran through every module and found nothing. Then it prints `clean`. Files for another system or with other build tags are not checked, and the command does not name them.
- A module that could not be checked in full is reported as `failed` with the reason, never as clean. The usual reason is a library that is not on this machine, because the scan downloads nothing: run `go mod download` in that module first. Code that does not compile, and a module without a Go package for this system, are reported as `failed` too.
- A folder that an `ignore` line of a `go.mod` leaves out is named as `left out` on the error output.
- `proofmill scan --json DIR` prints one finding for each file for [`detect`](../config.md#detect), which needs `scan` in `features.detect.sources` and prints the ticket that each one would make. Nothing becomes a ticket by itself: choose one, and create it in your tracker.
- Nothing in the repo can add or change a command. Go code of the repo is compiled and never started, and no C compiler, git or other program runs. The command runs on your machine and not in a sandbox, and it needs Go there. The image of the factory has no Go.

Known limits: only Go. Files with cgo are left out, so a package that needs one can be reported as `failed`. Go code that belongs to no module is not checked. `go.work` is not used, so a module that needs an unpublished module next to it, without a `replace`, is reported as `failed`.

## Fake tickets: `synthetic`

`proofmill synthetic` is the source of fake tickets for a test run. It needs no `factory.yaml`, asks no model and sends nothing.

```text
$ proofmill synthetic --seed 1 --count 30 --out /tmp/tickets
tickets: 30, seed: 1, folder: /tmp/tickets
```

- `SYN-1.json` is a ticket in the format of a connection of type `file`, so `path` can name the folder. It has no labels, so the route must not ask for one. `SYN-1.patch` solves it, and `repo/` holds the files as they are before the patches. Try one with `cd /tmp/tickets/repo && git init -q && git apply ../SYN-1.patch`. Without `git init`, and with the folder inside another repo, git skips the patch and reports no error.
- The same seed and count give the same bytes on every machine. Write the seed into your report, and the next person has the same tickets.
- `--count` is 1 to 1000. The folder must be new or empty, and a folder inside a `testdata` is refused, also through a symbolic link.
- Names and hosts are examples only. When a template holds something like an email address, a password, a token, an IP address or a host that is not `example.com`, the command names the template and the kind, and writes nothing.

Known limits: four kinds of small shell mistakes. The scan does not see the real name of a person, or of a host without a dot, so a new template needs a look by a person. Never make one from a real ticket, log or customer code without the approval of a person. These tickets come from this repo, so they do not replace the numbers and texts of a real tracker.

## Hand-back

`docs/factory/proof/<session>.md`, at most 150 lines, committed on your branch, with your last
message as its summary:

- the table: claim, what was done, what was seen, control, result (`proven`, `fixed`, `failed`, `UNPROVEN`)
- each mistake: what a user would have seen, the commit, the test that now holds it
- what stays unproven and what it needs
- commands that show it again

Merge local `main` into your branch before the end, and run the tests of what you changed again after it.

A later look at everything the factory merged by itself is in [second-look.md](second-look.md).

## Who proves what

The full briefs are in `docs/factory/proof/briefs`.

| Session | Features | Also |
|---|---|---|
| Tickets | 1 intake, 5 requests, 15 own GitLab, 16 Jira Data Center | every pair of tracker and forge with real numbers; one ticket over several runs: waiting, approved, changed, closed, reopened |
| Engine | 3 parallel, 4 sandbox, 13 models, 14 self-host, upgrade | the cluster tests on kind; one whole job with a real small model on this machine (llama.cpp server, an Apache-2.0 or MIT model below 1.5 GB) to prove the path, not the quality; gVisor with plain Docker inside a container of your own, if that works |
| Quality | 2 plan, 6 tests and fixes, 7 review, 8 deeper checks, all packs | the attacks with `PROOFMILL_JUDGE_ATTACKS=1`; are the planted defects still found, are good changes let through |
| People | 11 gates and roles, 12 audit and cost, autonomy, web panel | log in through a real provider (Dex or Keycloak in a container); every page, button, role and refusal of the panel in a browser against a running factory, by keyboard, on a phone's width |
| After | 9 after merge, 10 memory, 17 extend, `undo`, overlay, MCP | Argo CD on kind; reverts on a real GitLab too, not only Gitea |

The lead joins the branches, runs everything again on the joined code, and tests the panel last.
