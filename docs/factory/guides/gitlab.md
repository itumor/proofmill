# GitLab, from issue to merge request

This works with GitLab.com and with your own server, also with the free edition. The steps for models, images and packs are those of the [GitHub guide](github.md); this page has what is different. The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real).

## 1. Make a token

Make a user of its own for the factory, with the role Developer in the group or project, and a personal access token with the scope `api`. It needs the role Maintainer only if the factory should merge into a protected branch later.

The same token closes the issue [after the merge](../learn/README.md#see-the-merge-and-close-the-ticket).

A project access token works too, and is better when one project is enough. GitLab.com offers it in the paid plans only.

## 2. Write factory.yaml

```yaml
version: 1
connections:
  gl:
    type: gitlab
    url: https://gitlab.example.com:8443
    ca_file: company.pem
    token: "env:PROOFMILL_GITLAB_TOKEN"
routes:
  - from: { connection: gl, labels: [factory] }
    to:
      connection: gl
      repos: [platform/apps/api, platform/apps/web]
      order: [platform/apps/api, platform/apps/web]
    pack: [go, node]
models:
  planner:  { harness: opencode, provider: openai-compatible, url: "https://models.example.com/v1", model: MODEL-A, key: "env:PROOFMILL_MODEL_KEY" }
  writer:   { harness: opencode, provider: openai-compatible, url: "https://models.example.com/v1", model: MODEL-A, key: "env:PROOFMILL_MODEL_KEY" }
  reviewer: { harness: opencode, provider: openai-compatible, url: "https://models.example.com/v1", model: MODEL-B, key: "env:PROOFMILL_MODEL_KEY" }
features:
  model_choice:
    on: true
    prices:
      MODEL-A: { input: 0, output: 0 }
      MODEL-B: { input: 0, output: 0 }
```

- `url` and `ca_file` are only for your own server. Leave both out for GitLab.com. `ca_file` counts for this server alone.
- Nested groups, a port and a subfolder in the address work.
- With two repos, the tickets come from the first one. Set `path` on the connection for another place.
- **Several repos in one job** give one merge request each. Each names the ones that have to be merged first. Put only repos into one route that the same people may read, because the planner reads all of them.
- A model server in a private network needs no setting. Only another host that a worker must reach goes into `features.sandbox.allow_hosts`, with its network in `features.sandbox.private_ranges`.

## 3. Check it and start

In the folder of your `factory.yaml`, set the variables:

```bash
export PROOFMILL_GITLAB_TOKEN=... PROOFMILL_MODEL_KEY=...
```

Then check and run. `doctor` checks the settings and the connections and should end with `no problems found`. `run` should say `This run worked on` and the number of tickets.

```bash
proofmill doctor && proofmill run
```

## 4. Afterwards

- Protect the default branch. In the paid editions, ask for one approval.
- A merge request in which only skipped jobs ran has the CI state `none`, and the factory never merges it alone.
- An approval in the first seconds after opening may not count: GitLab records the first version of a merge request in the background.
