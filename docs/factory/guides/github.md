# GitHub, from issue to pull request

You need a repo on GitHub.com or on your own Enterprise Server, a model key, and the factory built as in the [README](../../../README.md). The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real).

## 1. Make a token

Use an account of its own for the factory, so that people can see what it did and approve its requests. Give that account write access to the repos of the factory and to nothing else, and make a **classic** token for it with the scope `repo`. If all repos of the factory are public, the smaller scope `public_repo` is enough. The same token closes the issue [after the merge](../learn/README.md#see-the-merge-and-close-the-ticket).

A fine-grained token does not work: GitHub does not let it read check runs, so the factory could never see your CI. `proofmill doctor` says so. GitHub describes the token of a GitHub App as able to do all of it: contents, pull requests and issues (read and write), checks and commit statuses (read). Nobody has tried one with the factory yet, and it ends after an hour.

Do not give it the scope `workflow`. Then a change of a workflow cannot even be pushed.

## 2. Build the images

```bash
make -C deploy image harness
```

This makes `proofmill:latest`, which holds the proxy of the workers, and the images of OpenCode and Codex. These two are harnesses: programs that run the model and write the change.

## 3. Write factory.yaml

`proofmill panel --local` can [write the first one for you](../govern/README.md#the-first-start), with one project and one model. Make a folder for `factory.yaml` and run every `proofmill` command in it; `./data` is made there. In the form, choose OpenCode or Codex under **Runs in**, because you have just built their images; Claude Code needs [an image of your own](../run/README.md#models). When `doctor` says that the price of the model is not known, add `features.model_choice.prices` as below. By hand, with a second model that reviews:

```yaml
version: 1
connections:
  gh: { type: github, token: "env:PROOFMILL_GITHUB_TOKEN" }
routes:
  - from: { connection: gh, labels: [factory] }
    to: { connection: gh, repos: [acme/website] }
    pack: [node]
models:
  planner:  { harness: opencode, provider: anthropic, model: MODEL-A, key: "env:PROOFMILL_ANTHROPIC_KEY" }
  writer:   { harness: opencode, provider: anthropic, model: MODEL-A, key: "env:PROOFMILL_ANTHROPIC_KEY" }
  reviewer: { harness: codex, provider: openai, model: MODEL-B, key: "env:PROOFMILL_OPENAI_KEY" }
features:
  model_choice:
    on: true
    prices: # US dollars for a million tokens, from the price list of your provider
      MODEL-A: { input: 3, output: 15 }
      MODEL-B: { input: 2, output: 8 }
limits: { parallel: 2, usd_per_run: 3, usd_per_day: 20 }
```

- Put the names and prices of your models in place of `MODEL-A` and `MODEL-B`. The reviewer must be another model than the writer.
- `pack` picks the checks: `go`, `node`, `python`, `terraform`, `helm`, `ansible`, or several of them.
- **Enterprise Server:** add `url: https://github.example.com`, and `ca_file: company.pem` if its certificate is private.

The packs run in public images. Get them once, in the folder of `factory.yaml`:

```bash
proofmill packs images | grep -v ^proofmill/ | xargs -n1 docker pull
```

Two images are not public. If your packs have `node`, build this one in the folder of your clone of Proofmill:

```bash
docker build --target browser -t proofmill/browser:1.66.1 packs/images
```

If your packs have `python`, build this one there:

```bash
docker build --target bandit -t proofmill/bandit:1.9.4 packs/images
```

## 4. Check it

```bash
export PROOFMILL_GITHUB_TOKEN=... PROOFMILL_ANTHROPIC_KEY=... PROOFMILL_OPENAI_KEY=...
```

When the panel wrote the file, use the names of the variables that you gave in its form.

```bash
proofmill doctor
```

It asks GitHub, looks for the image of the writer and checks the settings, and names every problem in one sentence. It does not call a model. When all is well, the last line is `no problems found`.

## 5. Give it a ticket

Make the label `factory` in the repo, open an issue and add the label. Then:

```bash
proofmill run
```

A model writes the plan, another container writes the change, and the pull request links the ticket and shows the evidence. The label `factory` turns into `proofmill-review`. In the terminal, look for `This run worked on 1 ticket` near the end.

You can also [write the plan yourself](../connect/README.md#trackers) in the text of the issue.

**Who adds the label decides.** On a public repo everybody can open an issue, and only people with the right to label can hand it to the factory. Read an issue of a stranger before you add the label.

## 6. Afterwards

- Protect the default branch, and ask for one review. The factory does not need to get around that.
- Look at one request in every detail before you raise `limits.parallel`.
- To undo a merged job: `proofmill undo <job>`, then merge its draft.
- To stop: run `proofmill stop` in the folder of `factory.yaml`, and `proofmill start` to go on. See [Stop it](auto-mode.md#stop-it).
