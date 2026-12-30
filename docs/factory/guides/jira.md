# Jira with GitHub or GitLab

The tickets are in Jira, the code is somewhere else. The steps for models, images, packs and the forge are in the guides for [GitHub](github.md) and [GitLab](gitlab.md). The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real).

## 1. Make a token

| | Jira Cloud | Jira Data Center |
|---|---|---|
| Account | one of its own for the factory | one of its own for the factory |
| Token | an API token. The variable holds `email:token` | a personal access token |
| Rights in the project | browse, transition issues, add comments | the same |

[After the merge](../learn/README.md#see-the-merge-and-close-the-ticket) the factory comments on the ticket and moves it to the status `done`. The workflow needs a step from the status `review` to that one which asks for no other field. `doctor` says so when the project has no such status, but it cannot see the step. When Jira refuses, the page of the job says why, and the ticket stays in review.

## 2. Write factory.yaml

Data Center, with a private certificate, to GitLab:

```yaml
version: 1
connections:
  jira:
    type: jira
    flavor: data-center
    url: https://jira.example.com
    ca_file: company.pem
    path: APP
    token: "env:PROOFMILL_JIRA_TOKEN"
    statuses: { todo: Ready, review: In Review, done: Done }
  gl: { type: gitlab, url: "https://gitlab.example.com", ca_file: company.pem, token: "env:PROOFMILL_GITLAB_TOKEN" }
routes:
  - from: { connection: jira, labels: [factory], query: "issuetype != Epic" }
    to: { connection: gl, repos: [team/app] }
```

To run it, add the blocks `models`, `features` and `limits` from the [GitHub guide, step 3](github.md#3-write-factoryyaml), and `pack` to the route. Without models `doctor` reports a problem; `pack` picks the checks.

Cloud, to GitHub:

```yaml
version: 1
connections:
  jira: { type: jira, flavor: cloud, url: "https://acme.atlassian.net", path: APP, token: "env:PROOFMILL_JIRA_TOKEN" }
  gh: { type: github, token: "env:PROOFMILL_GITHUB_TOKEN" }
routes:
  - from: { connection: jira, labels: [factory] }
    to: { connection: gh, repos: [acme/website] }
```

The same blocks and `pack` are needed here.

- `statuses` are the names in your workflow. The factory reads tickets in `todo` and moves them to `review` when the request is open. The workflow must allow that step for the account, or the job says so.
- `query` is JQL that is added to the project, the labels and the status.
- The ticket `APP-12` becomes the branch `proofmill/APP-12`, so Jira links the request by itself when it is connected to the forge.
- Two Jira servers with the same project key need a factory with its own data folder each, because a job is named after its ticket.

## 3. Check it and start

In the folder of your `factory.yaml`, set the variables. With the models of the GitHub guide, Data Center to GitLab needs:

```bash
export PROOFMILL_JIRA_TOKEN=... PROOFMILL_GITLAB_TOKEN=... PROOFMILL_ANTHROPIC_KEY=... PROOFMILL_OPENAI_KEY=...
```

Cloud to GitHub needs:

```bash
export PROOFMILL_JIRA_TOKEN=... PROOFMILL_GITHUB_TOKEN=... PROOFMILL_ANTHROPIC_KEY=... PROOFMILL_OPENAI_KEY=...
```

Then check and run. `doctor` should end with `no problems found`. `run` should say `This run worked on` and the number of tickets.

```bash
proofmill doctor && proofmill run
```

## 4. Know this

- The author of a ticket is the account that created it, not the reporter. Whoever changed the title or the description later counts as an author too, and cannot approve the plan.
- On Jira Cloud a person has no name in the API, only an account id. Write that id into `also` of the [policy file](../govern/README.md). It is the end of the address of the person's profile.
- A ticket with more changes than Jira returns at once (100 in the cloud) cannot be approved, because the factory cannot see everybody who wrote it. Make a new ticket in that case.
- No webhook is needed. The factory asks Jira at each run.
- The parts for Jira are tested against the public description of its API and not yet against a real server.
