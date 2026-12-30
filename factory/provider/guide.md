# How to add a provider to Proofmill

A provider is any program, in any language. It serves one *port*, which is one feature of the
factory: `intake`, `plan`, `scheduler`, `sandbox`, `request`, `tests`, `review_agent`,
`deeper_checks`, `after_merge`, `memory`, `gates`, `audit` or `model_choice`.

You need the `proofmill` program and nothing else. It holds this guide, the contracts and a test bench:

```
proofmill kit guide                                        this text
proofmill kit contract deeper_checks                       the JSON Schema of a port
proofmill kit check deeper_checks ./my-check               does my program keep the contract?
proofmill kit run deeper_checks start in.json ./my-check   call one verb with my own input
```

Every `kit` command except `kit guide` needs a `factory.yaml` in the current folder, so write that file
first. This one is enough to begin. No secret is read and no server is called, but a secret must
always be a reference: `env:NAME`, `file:path` or `exec:command`, never the value itself:

```yaml
version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: "http://127.0.0.1:3000", token: "env:PROOFMILL_FORGE_TOKEN" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [team/app] }
```

## 1. How your program is called

`<command> <verb>`: the verb is the last argument. One JSON document arrives on standard input:

```json
{"contract": "proofmill/deeper_checks/v1", "verb": "start", "idempotency_key": "9f2c...",
 "timeout_ms": 30000, "input": {"...": "..."}, "settings": {"on": true, "level": "strict"}}
```

- `input` follows `$defs/<verb>.in` of the contract. It is validated before it is sent.
- `settings` is your feature's block from `factory.yaml`, without `env`.

Write exactly one JSON document to standard output and end with exit code 0:

```json
{"output": {"handle": "job-1"}}
```

- `output` follows `$defs/<verb>.out`. A field that the contract does not name is an error, and so are
  more than 64 MiB.
- Exit code 10 means "try again". The same call comes again with the same `idempotency_key`, up to
  five times. Any other exit code is a failure, and what you wrote to standard error is shown.
- An unknown verb or an unknown handle must end with an exit code that is neither 0 nor 10.
- **Nothing else may be on standard output.** Send the output of programs that you start to
  standard error. Work that goes on after your program ended needs its own files instead, because
  the factory waits for whoever holds an output open: `./work > log 2>&1 < /dev/null &`.

## 2. Long work: start, status, cancel

The ports `plan`, `sandbox`, `tests`, `review_agent` and `deeper_checks` have three verbs. Each call
is a new process, so keep your state in files.

- `start` returns a `handle`. The same `idempotency_key` must return the same handle and must not
  start the work twice.
- `status` finds the handle inside `input`, as in every call:
  `{"contract": "...", "verb": "status", "input": {"handle": "job-1"}, ...}`. It returns
  `{"output": {"state": "running"}}` until the work ends. Then the state is `succeeded`, `failed` or
  `cancelled`, together with the result.
- `cancel` finds the handle in the same place. It stops the work and returns the state `cancelled`. It
  is also called for work that has ended. That is no error: return the state it ended with.

`start` may do quick work at once, and `status` then only returns the stored result. One call must
end within `call_timeout_s` (30 seconds by default). The whole job must end within `timeout_s` (600).

## 3. What your program can see

- `PATH`, an empty and temporary `HOME`, and the variables that `env` in the config names. It does
  not get the factory's own token or any other variable.
- The working folder is the folder of the `factory.yaml` that names the program; with an overlay that can
  be the one of the base. Only there or in a folder of your own can state
  survive, because `HOME` is deleted after each call.
- `source_archive` is the path of a tar file with the source on the same machine. Read it, do not
  change it. It is deleted when the job ends. It holds the base, without the patch.
- `patch` is a unified diff, as `git diff` prints it. An added line starts with `+`, and the line
  `+++ b/<file>` is a header.
- `checks_ref` is the full commit id of the base, where the checks and test files are taken from.
- `restore_paths` (port `tests`) are patterns of test files. A patch can rewrite its own tests, so
  take the files that match from the base before you run anything. A pattern without `/` matches a
  file name in every folder, and one that ends with `/` a whole folder.

An external program is trusted code: it runs as the user of the factory, not in the sandbox, so it
can read the files of that user. Run code from a patch only in a sandbox of your own.

## 4. A complete example

This check for the port `deeper_checks` refuses a patch that adds the word `FIXME`. It is written in
POSIX shell so that it runs anywhere. A real one is easier in a language with a JSON library.

```sh
#!/bin/sh
in=$(cat)
state=./.fixme-check; mkdir -p "$state"
field() { printf %s "$in" | sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
case "$1" in
start)
  h=$(field idempotency_key)
  # In JSON a new line inside the patch is \n, so an added line starts with \n+ and ends before the next \n
  if printf %s "$in" | grep -q '\\n+\([^\\]\|\\[^n]\)*FIXME'; then r=failed s='the patch adds FIXME'; else r=passed s='no FIXME added'; fi
  echo "{\"output\":{\"state\":\"succeeded\",\"evidence\":[{\"name\":\"fixme\",\"result\":\"$r\",\"summary\":\"$s\"}]}}" > "$state/$h"
  echo "{\"output\":{\"handle\":\"$h\"}}" ;;
status) cat "$state/$(field handle)" ;;   # an unknown handle fails here
cancel) echo '{"output":{"state":"cancelled"}}' ;;
*) echo "unknown verb $1" >&2; exit 2 ;;
esac
```

Turn it on:

```yaml
features:
  deeper_checks: { on: true, provider: [builtin, "exec:./fixme-check"] }
```

`builtin` is the factory's own provider of that feature. Leave it out to use only yours.

A path that starts with `./` is relative to the folder of `factory.yaml`. An interpreter works too:
`exec:python3 ./check.py`. The features `tests`, `review_agent` and `deeper_checks` take a list, and
then every provider has to pass. The other features take one.

For a secret, name the variable and where it comes from. A literal secret is refused:

```yaml
features:
  deeper_checks: { on: true, provider: "exec:./scan", env: { SCAN_TOKEN: "env:PROOFMILL_SCAN_TOKEN" }, level: strict }
```

A value that is no secret, such as `level` here, belongs next to `on`. It arrives in `settings`. If a
granted secret shows up in your output, the call is refused. Only the exact text is recognised, so never
print a secret in another form, such as base64.

## 5. What each port decides

| Port | The router trusts your answer for | It still does itself |
|---|---|---|
| intake | the tickets | refuses keys that are no branch name, and a second job for one `source_id` |
| plan | the plan | refuses repos outside the route and plans without checks |
| scheduler | who may write where | gives leases back |
| sandbox | the patch, as UTF-8 text: no binary data, copies or renames, 1 MiB at most | applies it to a clean copy, makes the patch again itself, then applies every check |
| request | opening, reading, merging a request | pushes the branch; `connections` needs `url` and `token` |
| tests, review_agent, deeper_checks | the evidence | no evidence counts as failed; the reviewer must name another model than the writer |
| after_merge | healthy, pending or broken | writes the revert itself and opens it as a draft |
| memory | the lessons | limits number and size |
| gates | a stricter answer | asks the built-in rules too, and both must allow |
| audit | a copy, sent by `proofmill audit-mirror` | keeps its own log |
| model_choice | harness and model | takes image and command from `harness` in the config |

What the contract alone does not say:

- **intake**: the `key` of a ticket names a branch, so it is made of letters, digits, `-` and `_`, 64
  characters at most, and starts with a letter or digit: `PROJ-1`, not `PROJ.1` or `team/app#1`. A
  ticket with another key only leaves a `ticket.refused` record in the audit log. A route that names
  `labels` takes only tickets that carry all of them, so send the labels too. Send a `source_id`
  again, with the same key, when somebody edited the ticket.
- **plan**: a plan that a person wrote in the ticket is used as it is, and your program is not asked.
- **scheduler**: an area is `<repo>:<file of the plan>`, or a folder when it ends with `/`. Whether two
  areas overlap is your decision.
- **sandbox**: `repo` says which repo the archive holds. A plan can name several, with one call for each.
  `image` and `command` are the worker of the config. A program with a worker of its own may ignore them.
  `limits` come from the `limits` of the config. `limits.usd` is a number, or the word `none` when the config
  sets no limit. Stop with an error when you do not know the word.
  The last answer of `status` may hold `transcript`: the JSON lines that Claude Code wrote for this session,
  16 MB at most. The factory searches it for secrets and keeps it for people to look at.
  It may also hold `provider_limits`, at most 20: what the provider of the model said about its own limits,
  such as `[{"provider": "Claude", "window": "week", "used": 0.41, "reset": "2026-12-31T19:00:00Z"}]`.
  `used` is a share from 0 to 1, and leave out what you do not know. A wrong entry is passed over.
- **request**: the branch is pushed before `open` is called, and `head` is the commit id that the forge
  shows for it. The address that `open` returns has to be on the host of the connection's `url`, and
  its last part has to be the number of the request. `undo` and `after-merge` read it from there.
- **review_agent**: `writer_model` is written as `provider/model`. `anthropic/x` and `x` are the same.
- **after_merge**: `healthy` ends the watch for good. Answer `pending` until you are sure.
- **memory**: `path` is `lessons/<owner>/<repo>/<name>.md`, and the name has only `a-z`, `0-9` and `-`.
- **gates**: `action` is `read`, `start`, `plan`, `approve` or `merge`. The factory asks for `merge`
  again right before it merges alone, which can be days after the start. Allow what you do not know:
  the built-in rules are asked as well.
- **model_choice**: `resolve` gets the role and the job, not the plan or its class. `harness` in the config says what a name stands for, for example
  `harness: { small: { image: my-worker, command: [work] } }`. The names of provider and model go into the
  records. The calls themselves still go to the model in `models` of the config.
  The answer may also say what your way is, for the setup page and `doctor`: `title`, `about` (one
  sentence), `needs` (what still has to happen, one sentence each) and `estimated` (nobody bills its
  dollars). The setup page asks each time that it is opened and waits five seconds at most.
- **usage**: `plan`, `review_agent` and `sandbox` may set `estimated: true` in it when nobody bills the dollars.

`kit check` does not call `renew` and `release` of `scheduler`, and it does not cancel work that still
runs: try these yourself. It asks for some verbs that the factory does not call today: `report` of
`intake`, `pick` of `scheduler`, `price` of `model_choice`, `draft_revert` of `after_merge`, and
`checkpoint`, `verify` and `export` of `audit` are reserved.

## 6. Prove it

1. `proofmill kit check <port> <command>` shows that the contract is kept.
2. Then show that your program finds something. Give it an input with a planted defect and one
   without, through `kit run`. For checks, look at `evidence` in the answer of `status`.
3. A check that cannot fail is no check.

`<command>` is the text of `provider`, with or without `exec:`. Both commands start your program in the
real folder with the settings and secrets of the feature in `factory.yaml`, and what it stores there
stays. The file for `kit run` holds only the `input`. The same input gets the same `idempotency_key`
each time, so a program that keeps its results answers with the old one: delete its state after a change.

`kit run` prints only `output`. For a job port, take the handle that `start` prints and pass
`{"handle": "..."}` to `status`.

## 7. Packs: rules for a language or tool, without a program

A pack is a folder with a `pack.yaml`. A route names it with a path that starts with `./`, or by its
name when it is built in:

```yaml
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [team/app] }
    pack: [python, ./packs/acme]
```

```yaml
# packs/acme/pack.yaml
name: acme
when: ["*.py"]                 # use the pack when a file of the repo matches
restore: [tests/]              # test files: always taken from the base, never from the patch
tests:
  - { name: unit tests, image: python, run: sh test.sh }
checks:
  - name: no print
    steps:                     # findings go to a file, one on each line; only new ones count
      - run: |
          grep -rn --include='*.py' 'print(' . | cut -d: -f1 > .proofmill-run/out/findings
```

Optional files: `prompts/plan.md`, `prompts/write.md`, `prompts/review.md` and
`skills/<name>/SKILL.md`. The factory gives them to the model of that step.
