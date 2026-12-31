# Trackers and forges

A route reads tickets from one connection and opens requests on another. Every tracker works with every forge.

```yaml
connections:
  jira:   { type: jira, flavor: data-center, url: "https://jira.example.com:8443/jira", token: "env:PROOFMILL_JIRA_TOKEN", path: KAN, ca_file: /etc/ssl/company.pem }
  gitlab: { type: gitlab, url: "https://gitlab.example.com:8443", token: "env:PROOFMILL_GITLAB_TOKEN", ca_file: /etc/ssl/company.pem }
routes:
  - from: { connection: jira, labels: [factory] }
    to: { connection: gitlab, repos: [group/sub/api, group/sub/web], order: [group/sub/api, group/sub/web] }
```

## Trackers

`path` is the place that holds the tickets. If tracker and forge are the same connection, the first repo of the route is the default.

| `type` | `path` | `query` | Token |
|---|---|---|---|
| `jira`, `flavor: data-center` | project key | JQL | personal access token, or `user:password`. REST v2 |
| `jira`, `flavor: cloud` | project key | JQL | `email:token`. REST v3 |
| `linear` | team key | `IssueFilter` as JSON | personal API key |
| `github` | `owner/repo` | search terms, for example `milestone:"1.0"` | personal access token. For an Enterprise Server set `url` to its address |
| `gitlab` | full path with all groups | `milestone=1.0&assignee_username=ann` | token with scope `api` |
| `gitea` | `owner/repo` | list parameters | token |
| `file` | folder with one YAML or JSON file for each ticket; `key`, `title` and `author` are needed, `body`, `labels`, `plan` and `schedule` are optional | | none |

**Labels.** A ticket must have all labels of the route. On Gitea they must be labels of the repo itself: its search ignores labels of the organization, so the factory refuses them after the first one. On GitHub, GitLab and Gitea a status is a label too, and the first label of the route means "to do". If `statuses` gives another name for `todo`, a ticket needs that label and all labels of the route. After the job it is replaced by `proofmill-review`. A ticket that has both counts as reviewed: to put one back, remove `proofmill-review` too. Other labels change nothing in the job, also not a plan that waits for approval.

**After the merge** the ticket gets the status `done` and is closed: [how, when not, and how to turn it off](../learn/README.md#see-the-merge-and-close-the-ticket). The token needs these rights in the tracker:

| | To comment, change the status and close |
|---|---|
| GitHub | a classic token with the scope `repo`, or `public_repo` when the repo is public; the account needs the role Write, because the first use of a label makes it. Triage is enough when the labels exist |
| GitLab | scope `api`; the role Reporter or higher |
| Gitea | scope `write:issue` and `read:user`; write access to the issues of the repo |
| Jira | the project permissions browse projects, add comments and transition issues, and a step in the workflow from "review" to "done" |
| Linear | a personal API key that may write, of a member of the team |

**Status names.** Defaults are `To Do` (Linear: `Todo`), `In Review` and `Done`. Other names, for each connection:

```yaml
features:
  intake: { on: true, statuses: { jira: { todo: Bereit, review: In Prüfung, done: Fertig } } }
```

**Same event twice.** The ticket key names the branch, for example `proofmill/KAN-12`, or `proofmill/acme-app-12` for issue 12 of `acme/app`. Other repo names get a part of a hash, for example `proofmill/acme-web-app-1f2e3d4c-12`, because `web_app` and `web-app` would meet otherwise. If a request for that branch exists in any state, no second one is opened, and nobody pays for a plan again. This also holds when the factory's database is lost. So a ticket whose request was closed does not start again: write a new ticket. On Gitea a closed or merged request counts only while the default branch keeps its name, because Gitea finds a request by both branches.

**One name for one job.** Approvals, costs and `undo` know a job by its key. Two servers with the same project, for example two Jira servers with `KAN`, or `acme/app` on GitHub and on GitLab, need a factory with its own data folder each; it refuses to start otherwise. Keep the spelling of `path`, also its capital letters: another spelling makes other names.

**What an approval survives.** A plan that waits or is approved is kept when labels, the status, `limits`, `features`, `models` or other parts of the route change, and when the ticket is closed and opened again. It is made again, and has to be approved again, when the text of the ticket, the plan in it, or the list of repos changes. Other labels or another `query` of the route give it a new folder, and waiting plans are made again.

**Plan in a ticket.** Until a model writes plans, a person can put one in the text. It starts with a line `proofmill-plan:` and ends with the first line that is not indented. A code block around it is fine.

```yaml
proofmill-plan:
  scope: Multiply instead of add
  risk_class: code
  changes:
    - { repo: group/sub/api, files: [times.sh] }
    - { repo: group/sub/web, files: [web/] }
  acceptance_checks:
    - { name: unit test, command: sh test.sh }
  expected_result: sh test.sh passes
```

`files: [..]` instead of `changes` means the first repo of the route. A ticket file can hold the same plan in its text (`body`) or as a map with the name `plan`, not both.

A refactoring adds `behaviour: unchanged` to the plan and `regression: true` to at least one check, which then has to pass before and after the change ([Regression checks](../judge/README.md#regression-checks-for-a-refactoring)).

A plan that does only a part of the ticket says what is left, for example `remaining: The page for the settings`. The ticket then stays open after the merge ([Partly done](../learn/README.md#when-only-a-part-of-the-ticket-is-done)). A blank text is refused; without the field the merge closes the ticket.

The first line stands alone at the left, every other line is indented with spaces. A ticket with two plans, a line of the plan that is indented with a tab, or one that stands at the left is refused, because half a plan would hide a check.

**Author.** The author of a ticket is the account that created it, not the Jira reporter, because a reporter can be changed.

### Requests from bots

`proofmill webhook --connection <file connection> --secret env:PROOFMILL_WEBHOOK_SECRET` stores each request as a ticket file in JSON. The secret needs 16 characters or more. The body is JSON of at most 1 MB with the fields of a ticket file; `title` and `author` are needed. The header `X-Hub-Signature-256` holds `sha256=` and the HMAC-SHA256 of the body, as in GitHub's webhooks. It answers 201 for a new ticket, 200 for the same one again 409 when another event has the key, and 500 when it could not store the ticket and the sender should try again. The key becomes `webhook_<key>`, so that no bot can take the branch of another ticket. People who can write to the ticket folder choose keys freely, so keep keys like `KAN-12` out of it when a Jira route uses the same repo. The author becomes `webhook:<author>`. It listens on this machine only; put a proxy with TLS in front of it.

Webhooks of the trackers themselves are not needed, because polling finds the same tickets.

### Updates from Renovate and Dependabot

These bots open requests and write no tickets. With `bots` a project hands their updates over when the CI fails. It is off by default.

```yaml
routes:
  - from: { connection: tickets }
    to: { connection: github, repos: [acme/app] }
    bots: ["renovate[bot]", "dependabot[bot]"]
```

- **Which requests.** Each run looks at the open requests of `repos` that merge into the default branch. One becomes a job when its CI failed and its author is exactly one of these accounts, also in capital letters. So `renovate-bot` does not stand for `renovate[bot]`. Use the login that the forge shows, in quotes because of the brackets. On GitLab and Gitea it is the name of the account that you gave to the bot. A CI that is running, was canceled or does not exist starts nothing, and neither does a request from a fork.
- **What the job gets.** The title, the text with the release notes, the diff and the end of the CI log become the text of its ticket, as data and never as instructions. Long texts are cut. A `proofmill-plan` in it is not read. The writer starts from the newest default branch with the update on it. On Gitea the log is only the description of each failed status.
- **What comes out.** The factory opens its own request, for example on `proofmill/bot_acme-app-12` for request 12 of `acme/app`. It holds the update and its repair, and names the original one. The factory never pushes to the branch of the bot, and does not close its request: the bots do that themselves when the update is on the default branch. A change that takes a part of the update back is refused.
- **One job for each request.** A second look, or a new push of the bot, makes no second request. As long as the factory has not opened its own, a new push replaces the older update. When the update does not fit on the default branch any more, the job waits until the bot has brought it up to date.
- **Risk.** Plan, checks, review, limits and autonomy are those of every other job. The class is at least `dependency`. A new major version, by the title, the list of updates or the diff, never goes above `propose`, so a person merges it.
- **Which forges.** GitHub, GitLab and Gitea. A forge that is a program of your own cannot list these requests; the run says so.

### Schedules

A ticket file with `schedule: { every: 168h, at: 3h }` makes a new ticket each week on Monday 03:00 UTC. Missed periods are not made up. The first ticket comes at the first such time after the file was written.

## Read feedback by theme: `feedback`

Feedback is not work by itself. `proofmill feedback DIR` helps a person to read a folder of it before anyone
writes a ticket. It reads the `.txt` and `.md` files of the folder, one item for each file, and groups those
that share words:

```text
items: 5, groups: 2, in no group: 1, refused: 1
crash, login, phone  items: 2
  cat.txt
  dan.md
csv, export, invoice  items: 2
  ann.txt
  bob.md
in no group
  eve.txt
fay.txt refused: it has no text
```

- A group has the name of up to three words that most of its items share. All items of a group share at least one word, and each item is in one group at most.
- A word that every item holds, such as the name of the product, is used last. It then makes one group of the items that no other word groups.
- It counts words and understands nothing. Two people who say the same in different words end in different groups. The list of words that never count, such as "please", is English.
- Folders inside the folder and hidden files are left out. An empty file, a link and a file over 1 MB are refused and named.
- The command creates no ticket, writes no file, and sends nothing to a model or anywhere else. It prints file names and the words of the groups, so look at them before you share the output: a name that two people mention can be one of these words.
- Do not put feedback into the folder of a connection of type `file` or send it to the webhook: what arrives there is work.

## Check draft tasks: `tasks check`

`proofmill tasks check tasks.yaml` checks how a person split one objective into small tasks. It writes no ticket and no other file, asks no tracker and no forge, and calls no model. Read the list, and create the tickets by hand.

```yaml
objective: Customers can see their orders
tasks:
  - { key: orders-api, title: List the orders of a customer, repo: group/sub/api }
  - { key: orders-page, title: Show the orders, repo: group/sub/web, after: [orders-api] }
  - { key: orders-help, title: Explain the page, repo: group/sub/web, after: [orders-page] }
```

`after` names the tasks that a task waits for. The command prints one line for each task: its place, key, repo and the tasks it waits for, or `-` for none. A task stands after those it waits for, and otherwise the order of the file stays.

```text
1  orders-api  group/sub/api  waits for: -
2  orders-page  group/sub/web  waits for: orders-api
3  orders-help  group/sub/web  waits for: orders-page
```

The repos come from the routes of `factory.yaml`; `--config` names another file and may also stand behind the command. The command ends with exit code 1 and says why when

- the objective or the list is empty, or the file has a field that is not in the example;
- a key is missing, is there twice or does not fit into the name of a branch, or `after` names an unknown task or the same one twice;
- tasks wait for each other in a cycle. The error names each of them;
- a repo is not in the route. With several routes, one of them must have all repos of the file;
- a task waits for one in a repo that comes later in the `order` of the route, or in `repos` when there is no `order`. If several routes have all repos, it is enough that the tasks fit one of them.

## Forges

| | GitHub | GitLab | Gitea |
|---|---|---|---|
| Token needs | a classic token with the scope `repo` (`public_repo` is enough when all repos are public), or one of a GitHub App with contents, pull requests, issues: write and checks, commit statuses: read. Fine-grained tokens cannot read checks | role Developer, or Maintainer to merge into a protected branch; scope `api` | an account that may write to the repo; scopes `write:repository`, `write:issue`, `read:user` |
| Approvals that count | of this head, by people with write access | of this head, by Developer and above; one from the first seconds after opening may not count | of this head, official, not stale, and the person can still write |
| CI | check runs and commit statuses | head pipeline or that of the merged result, with the logs of failed jobs | commit statuses |

- **Merge** works only for an open request whose head is the judged commit. The factory compares it, and the forge compares it again in the merge call.
- **`approver`** is the token of a second account, which approves what the factory [merges at once](../govern/README.md#merge-at-once). It needs the same scopes and the right to write to the repo. The token of a GitHub App does not work here. The panel refuses to move such a connection to another server, and no other connection or model may use this variable: change it in the file.
- **Who may write** is a question of the merge at once. On Gitea only an admin of the repo gets an answer about others, so the account of the factory needs that role there. Without it a person merges.
- **Several repos:** requests open in the order of `order`. Each names the earlier ones in the line `Merge first: ...` below the patch hash, and the factory refuses to merge out of order. Text below that line cannot weaken it: every such line counts. Whoever removes the line, or merges by hand on the forge, removes the order.

  With `tests: { on: true, together: true }` in `features`, off by default, a plan that changes more than one repo is checked as one change. After all repos are written, and before anything is pushed, each acceptance check runs in one sandbox that holds the patched copies of all repos of the plan in `repos/<name>`. `<name>` is the last part of the name of the repo, or the whole name with dashes, such as `team-web`, when two repos end alike. A check starts in the folder of its repo, so it finds another one at `../<name>`; a check without a `repo` runs once in the folder of each. When a check fails, the job ends as refused, no repo gets a request, and `proofmill results` names the repo of that check.

  The tests of the packs, the deeper checks and the review still run for each repo alone. So do the acceptance checks when the factory repairs a request that is already open, and a check that reads `../<name>` fails there. The writer gets no new try after a joint check failed. A provider of tests other than `builtin` cannot do this, and then the job is refused before the writer starts. The setting only holds back the opening of requests: the order and the merge stay as they are.

- **`doctor` does not see the scopes of a token.** It reads, and changes nothing. With a token that may read tickets but not write them, the request opens, the ticket keeps its label, and only the log of the run says so.
- **Rate limits.** The factory waits up to a minute and tries a read four or five times, also when GitHub answers 403 instead of 429. After that the job fails, and the next run tries again.
- **Redirects are refused.** Use the final address of the server and the current name of a repo.
- **Drafts:** GitHub gets `draft: true`, GitLab the title `Draft: ...`, Gitea the title `WIP: ...`. The factory refuses to merge a draft, and so does the forge. GitHub has no drafts in private repos of its free plan; there the request is not opened and the job says why.
- **CI of a commit** (after a merge) is `none` when its run was canceled or skipped, because often a newer push stopped it. For a request the same counts as failed.
- **CI "none"** also means that only skipped jobs ran, or, shortly after a push, that nothing has started yet.
- **`ca_file`** of a tracker is trusted for the host and port of that tracker only. It does not work through an HTTP proxy (`HTTPS_PROXY`): there the connection fails, so list the tracker in `NO_PROXY`.
- **Who changed a ticket.** The factory asks Jira, GitHub and GitLab who changed title or text, and none of these people can approve the plan. Gitea and Linear do not say it. There the page of approvals says "unknown", and an approver must not approve text that they wrote.
- **Hidden plans.** A plan inside an HTML comment, the attribute of a tag or a link definition is refused, because nobody sees it. A plan in a folded section (`<details>`) is used: readers see the fold and can open it. So open the folds of a ticket before you give it the label.
- **Repos of one route** share what the planner reads. Put repos with other readers into another route.

## Secrets: gitleaks

Before the factory sends anything to a forge or a tracker, gitleaks looks at it in the sandbox: the commits of every push with their messages, the title and text of a request, comments, and tickets that the factory writes. This needs no setting, and `deeper_checks` does not change it. [What happens with a finding](../../../SECURITY.md#secrets-in-what-is-sent).

**Get the image first.** `proofmill packs images` lists it while `deeper_checks` is on ([how to pull the list](../guides/github.md)). With `deeper_checks` off it is not in the list, so pull the image that `proofmill doctor` names as missing. Without it nothing is pushed and no request opens. To take it from a registry of your own, set `deeper_checks: { images: { gitleaks: ... } }`. That block may stay switched off.

**The history of a repo.** The first run of a project looks once at the whole history of each repo: all branches and tags, with the messages of commits and tags. `proofmill doctor` and the page "Setup" of the panel show what it finds, with rule, file and commit and never the value. These findings stop no new change. Revoke each secret, because everybody with a clone has it. When the scan does not work, the next run tries again. It needs the feature `audit`, which keeps the result.

**A false alarm.** Allow it on the target branch, in one of two files at the top of the repo:

- `.gitleaksignore` names one place on each line: `path/to/file:rule:line`, or `commit:path/to/file:rule:line` for a commit that will not change. The words of the job hold all parts. An entry without a commit is for one line, so it stops working when the line moves.
- `.gitleaks.toml` changes the rules, as in the manual of gitleaks. Start it with `[extend]` and `useDefault = true`, or only your own rules count.

Only the version on the target branch counts. A change that brings its own exception is still refused, and a person has to merge every change of these files. A comment `gitleaks:allow` in the code has no effect. Neither file helps with the title and text of a request, a comment or a ticket, because they are looked at before a branch is known, with the rules of gitleaks itself: change the words there.

## Test with a real service

`go test -v -run TestLive ./e2e/connect` reads from each service whose variables are set, and skips the others. It asks once for the tickets and once for the default branch, and it changes nothing. A token that is wrong on purpose must fail.

| Service | Variables |
|---|---|
| GitHub.com | `PROOFMILL_GITHUB_TOKEN`, `PROOFMILL_GITHUB_REPO` |
| GitHub Enterprise Server | `PROOFMILL_GHES_URL`, `PROOFMILL_GHES_TOKEN`, `PROOFMILL_GHES_REPO` |
| Jira Cloud | `PROOFMILL_JIRA_CLOUD_URL`, `PROOFMILL_JIRA_CLOUD_TOKEN`, `PROOFMILL_JIRA_CLOUD_PROJECT` |
| Jira Data Center | `PROOFMILL_JIRA_DC_URL`, `PROOFMILL_JIRA_DC_TOKEN`, `PROOFMILL_JIRA_DC_PROJECT` |
| Linear | `PROOFMILL_LINEAR_TOKEN`, `PROOFMILL_LINEAR_TEAM` |

The tests below cover what `TestLive` does not. Each one skips when a variable is missing and names it. Each has a twin that ends in `OnStubs` and runs without the internet. Tokens and keys stay in the environment: never write one into the repo, a ticket or a command that you share. After a run, a person enters the result in `STATUS.md`: `proven` with the date, or `failed` with an issue of its own.

### Models

```sh
go test -count=1 -v -run '^TestLiveModels$' ./factory/proxy
```

It sends one short request with a limit of 32 output tokens through the model proxy, and it costs a very small amount. The answer must have status 200 and a measured usage. A second request with a wrong key must fail.

| Provider | Variables |
|---|---|
| Anthropic | `PROOFMILL_ANTHROPIC_KEY`, `PROOFMILL_ANTHROPIC_MODEL` |
| OpenAI | `PROOFMILL_OPENAI_KEY`, `PROOFMILL_OPENAI_MODEL` |
| Bedrock | `PROOFMILL_BEDROCK_KEY` (`ACCESS:SECRET`, with `:SESSION` if there is one, or a Bedrock API key), `PROOFMILL_BEDROCK_URL` (`https://bedrock-runtime.<region>.amazonaws.com`), `PROOFMILL_BEDROCK_MODEL` |
| Vertex | `PROOFMILL_VERTEX_KEY` (JSON of a service account, or an access token), `PROOFMILL_VERTEX_URL` (ends with `/v1/projects/<project>/locations/<region>`), `PROOFMILL_VERTEX_MODEL` (a Claude model) |

This proves the calls and not whole jobs. `go test ./e2e/run -run TestExam -v -timeout 3h` with `PROOFMILL_ANTHROPIC_KEY` runs whole jobs with OpenCode; it needs Docker, and `PROOFMILL_EXAM_USD` limits what it spends (default 20). Claude Code with an API key is still open: it needs an image that a person builds who accepts its terms, see [Run](../run/README.md).

### Logins

```sh
go test -count=1 -v -timeout 20m -run '^TestLiveLogin$/^Entra$' ./factory/web
```

Use `Okta` or `Google` instead of `Entra` for the others. Register a client of the type "web" at the provider, with the redirect address `http://localhost:8470/callback`. The test starts the panel on `http://localhost:8470`, prints the address, and waits five minutes for the person to log in with a browser on the same machine. Stop a panel of your own that uses this port. The person gets the role viewer in a temporary policy, and the test checks the record of the login.

| Provider | Variables |
|---|---|
| Entra | `PROOFMILL_ENTRA_ISSUER` (`https://login.microsoftonline.com/<tenant>/v2.0`), `PROOFMILL_ENTRA_CLIENT_ID`, `PROOFMILL_ENTRA_CLIENT_SECRET`, `PROOFMILL_ENTRA_PERSON` |
| Okta | `PROOFMILL_OKTA_ISSUER`, `PROOFMILL_OKTA_CLIENT_ID`, `PROOFMILL_OKTA_CLIENT_SECRET`, `PROOFMILL_OKTA_PERSON` |
| Google | `PROOFMILL_GOOGLE_ISSUER` (`https://accounts.google.com`), `PROOFMILL_GOOGLE_CLIENT_ID`, `PROOFMILL_GOOGLE_CLIENT_SECRET`, `PROOFMILL_GOOGLE_PERSON` |

Leave the secret out only for a public client. The `_PERSON` is the mail address. `PROOFMILL_LOGIN_CLAIM` is optional and holds for all three: `email` is the default, and `sub` is for a provider that sends no `email_verified`, such as Entra. With `sub` the `_PERSON` is the `sub` of that person. If you do not know it, put in any word and log in once: the test fails and names the right one.

### A merge without a person

> **This test merges a request.** Use a repo made for this. It runs only when a `_MERGE_REQUEST` variable is set, never because of the variables that `TestLive` reads.

```sh
go test -count=1 -v -run '^TestLiveMerge$' ./factory/forge
```

| Forge | Variables | Optional |
|---|---|---|
| GitHub.com | `PROOFMILL_GITHUB_TOKEN`, `PROOFMILL_GITHUB_REPO`, `PROOFMILL_GITHUB_MERGE_REQUEST` | `PROOFMILL_GITHUB_APPROVER_TOKEN` |
| GitLab.com | `PROOFMILL_GITLAB_TOKEN`, `PROOFMILL_GITLAB_REPO`, `PROOFMILL_GITLAB_MERGE_REQUEST` | `PROOFMILL_GITLAB_APPROVER_TOKEN` |

`_MERGE_REQUEST` is the number of an open request, no draft, whose CI has passed and that nobody approved. The test checks that a wrong head is refused, by the factory and by the forge. With the token of a second account, that one approves first; it must not be the author. Then the test merges the request. The [token needs](#forges) the usual rights.

This proves the calls to the forge. It does not prove the whole decision of [`auto_now`](../govern/README.md#merge-at-once), for example who asked for the change and what the checks said.

### A revert request

> **This test pushes a branch and opens a request.** Use a repo made for this. It runs only when `PROOFMILL_GITHUB_REVERT_REQUEST` is set.

```sh
go test -count=1 -v -run '^TestLiveRevert$' ./factory/afterwards
```

It needs `PROOFMILL_GITHUB_TOKEN`, `PROOFMILL_GITHUB_REPO` and `PROOFMILL_GITHUB_REVERT_REQUEST`, the number of a merged request in that repo, and `git`. It opens a draft that reverts the request, asks GitHub whether it is there as a draft, and prints its address. It merges nothing. Look at the draft and close it. Each merged request works once, because the factory finds the earlier revert again. GitHub has no drafts in private repos of its free plan, so take a public repo there.
