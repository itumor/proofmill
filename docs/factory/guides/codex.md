# Codex with a model of OpenAI

One company's model writes and the other one's reviews, so a mistake that one of them does not see has a second chance to be found. This guide adds Codex to a factory that already works, first as the reviewer and then as the writer.

**Nobody has run the steps of this guide with a real key yet.** On 2026-12-31 a real model of OpenAI reviewed 20 test cases and one whole job in another way, with a person's own plan in a private build: `RESULTS.md` has the numbers, and 5 false alarms are among them. The tests run the real Codex 0.180.0 in the sandbox against a stand-in server. They show that the settings, the key, the commands and the cost work together. They say nothing about how well a model of OpenAI writes, what a job with a key costs, or how the real server answers. The names, options and prices below come from the documentation of OpenAI on 2026-12-30.

You need Docker, Go, `make`, a clone of Proofmill, and a `factory.yaml` that works, for example from the [GitHub guide](github.md).

## 1. Make a key

Make a project for the factory [at OpenAI](https://help.openai.com/en/articles/9186755-managing-projects-in-the-api-platform) and an API key in it. OpenAI [recommends an API key](https://learn.chatgpt.com/docs/auth) for automated work. Give the project [a monthly limit](https://developers.openai.com/api/docs/guides/spend-limits) and turn on "Enforce a hard limit", because without it the limit may not stop anything.

Give the key to this shell only. Paste it and press Enter; the command does not show it:

```bash
read -rs PROOFMILL_OPENAI_KEY && export PROOFMILL_OPENAI_KEY
```

The proxy outside the sandbox adds the key to each call, and Codex never sees it. A login with a ChatGPT plan does not work here, on purpose. Codex starts in every job with a new and empty `CODEX_HOME`, so nothing from the `~/.codex` of a person reaches a job. It does read `AGENTS.md` and `.agents/skills` in the repo of the ticket, because they belong to the repo.

## 2. Build the images

In the folder of your clone of Proofmill:

```bash
make -C deploy image harness
```

Do this also when you already have `proofmill-codex:0.180.0`. An older build lacks a program that Codex needs to run commands with the models of OpenAI, and every command of a job would fail. This prints the path of the program, or an error when the image is too old:

```bash
docker run --rm --entrypoint ls proofmill-codex:0.180.0 /usr/local/bin/codex-code-mode-host
```

## 3. Measure it as a reviewer

The same 20 changes for a model of each company, 10 of them with a planted defect. **Both commands cost money.** The first one asks `gpt-6.2-sol`, with the settings in [reviewer-openai.yaml](../../../e2e/judge/reviewer-openai.yaml):

```bash
make review-score CONFIG=e2e/judge/reviewer-openai.yaml
```

The second one asks Claude and needs `PROOFMILL_ANTHROPIC_KEY`:

```bash
make review-score
```

Compare the last lines: `found N of N defects, N false alarms on N clean changes`, and `cost`. When `no usable answer` is not 0, the line of each such case ends with the reason. Repair that first, because the score then says little about the model. Both commands book their cost in `bin/review-score` and share the limit of 20 US dollars for one day. [Measure a reviewer](../judge/README.md#measure-a-reviewer) explains every line.

## 4. Codex reviews

Change one line below `models` in your `factory.yaml` and leave the planner and the writer as they are:

```yaml
models:
  reviewer: { harness: codex, provider: openai, model: gpt-6.2-sol, key: "env:PROOFMILL_OPENAI_KEY" }
```

If your roles reach their models through a program of your own (`features.model_choice.provider` or `roles` has a value that starts with `exec:`), add `roles: { reviewer: builtin }` there, or the line above has no effect.

| Model | Input | Cached input | Output | For |
|---|---|---|---|---|
| `gpt-6.2-sol` | 2.00 | 0.10 | 10.00 | everyday work |
| `gpt-6.3-astra` | 8.00 | 0.40 | 40.00 | demanding work |

US dollars for a million tokens, from the [price list](https://developers.openai.com/api/docs/pricing); [the models of Codex](https://learn.chatgpt.com/docs/models) has more. Proofmill knows the prices of both. For a model that it does not know, `doctor` asks for `features.model_choice.prices`. OpenAI takes twice the price for input, and one and a half times for output, when a request has more than 272,000 input tokens. Proofmill counts the normal price, so the hard limit at OpenAI is the one that holds then.

Make one small ticket for the factory, as you always do. Then check the settings and run it, in the folder of `factory.yaml`. The run costs money for the planner and the writer too:

```bash
proofmill doctor
```

```bash
proofmill run
```

`doctor` calls no model, so the first call with your key is the one in the job. A factory that is already running sees the new file, but not the new variable: end it and start it again in this shell.

## 5. What to look at

```bash
proofmill results --days 1
```

- **Cost:** the table names each role with its model, its calls and its dollars. Compare it with the usage page of the project at OpenAI.
- **The review:** read its findings in the pull request. Are they true, and does it name what the writer of the other company missed?
- **A job that failed:** its reason holds the last answer of the model server. `status 401` is a wrong key, `status 404` a model that your project may not use, and `status 429` a limit at OpenAI.
- **The log:** `proofmill audit-export` prints every record. Those with the action `usage` are the calls that a model answered, with role, model, tokens and dollars.

The page of a job in the panel does not show the steps of Codex as it does for Claude Code, because only Claude Code leaves a transcript.

## 6. Codex writes

Swap the companies, so that no model reviews its own work, and leave the planner as it is. Proofmill does not know the price of every new model of Claude, so this one has its price here:

```yaml
models:
  writer:   { harness: codex, provider: openai, model: gpt-6.2-sol, key: "env:PROOFMILL_OPENAI_KEY" }
  reviewer: { harness: opencode, provider: anthropic, model: claude-sonnet-5-6, key: "env:PROOFMILL_ANTHROPIC_KEY" }
features:
  model_choice:
    on: true
    prices:
      claude-sonnet-5-6: { input: 2, output: 10, cache_read: 0.10, cache_write: 2.50 }
```

A writer runs the checks of the plan, so its image needs the tools of your project. The image from step 2 has only `bash`, `git` and `ripgrep`. For a Go project, put this into a file `codex-go.Dockerfile`:

```dockerfile
FROM golang:1.26-alpine
RUN apk add --no-cache bash git make ripgrep
COPY --from=proofmill-codex:0.180.0 /usr/local/bin/codex /usr/local/bin/codex-code-mode-host /usr/local/bin/
USER 65532:65532
```

```bash
docker build -t my-codex-go:1 - < codex-go.Dockerfile
```

Then name it in the same block, and run `proofmill doctor` and `proofmill run` again:

```yaml
features:
  model_choice:
    on: true
    images: { codex: "my-codex-go:1" }
```

## 7. When a model is not available

`failover` sends a call to the next model of a role when the first one gives no answer in 3 minutes, or answers with 500, 502, 503, 504 or 529. A chain has **one** address and **one** key. So a chain from one company to the other needs a gateway that offers both under one address, and with Codex the gateway has to speak the Responses API for both. Without a gateway a chain stays with one company.

```yaml
models:
  reviewer: { harness: codex, provider: openai-compatible, url: "https://gateway.example.com/v1", model: MODEL-A, models: [MODEL-B], key: "env:PROOFMILL_GATEWAY_KEY" }
features:
  model_choice:
    on: true
    failover: true
    prices: # what the gateway takes, in US dollars for a million tokens
      MODEL-A: { input: 2, output: 10 }
      MODEL-B: { input: 3, output: 15 }
```

`proofmill doctor` prints the chain. No model may be in the chain of the reviewer and in the one of a writer. When the second model takes over, the log has a record for both: the one that failed counts 0 dollars, or its highest price when it ran out of time, and the other one counts what it used. A refusal such as 401 or 429, and a server that cannot be reached at all, do not move the call to the next model.

## Go back

Put the old lines back into `factory.yaml` and run `proofmill doctor`. The next job uses them, and a job that has started ends with the model that it began with. Then delete the key at OpenAI and run `unset PROOFMILL_OPENAI_KEY`.
