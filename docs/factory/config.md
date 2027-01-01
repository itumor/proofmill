# Reference for factory.yaml

Generated from `factory.schema.json` by `python3 contracts/reference.py`. Do not edit it by hand.

A complete example is `examples/factory.example.yaml`. `proofmill doctor` checks a file and explains each problem in one sentence. `<name>` stands for a name that you choose.

## version

Version of this file format. Always 1.

## connections

The trackers and forges that the router talks to. Each has a name of your choice.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `<name>.type` | `jira`, `github`, `gitlab`, `gitea`, `linear`, `file` | **required** | What is on the other side. `file` reads tickets from YAML files in a folder. |
| `<name>.flavor` | `cloud`, `data-center` |  | Only for Jira, where it is required: Jira Cloud or your own Data Center server. |
| `<name>.url` | text |  | Address of the server, with port and subfolder if there are any. Needed for Jira, Gitea and every server of your own. Without it GitHub, GitLab and Linear mean the public service. |
| `<name>.token` | text |  | The credential for this connection. Only the router sees it. A reference: `env:NAME`, `file:/path` or `exec:command`. A literal secret does not validate. |
| `<name>.ca_file` | text |  | File with the certificate authority of a server with a private certificate, relative to this file. It is trusted for this server only. |
| `<name>.approver` | text |  | The credential of a second account on this forge, as a reference like `token`. It gives an approving review to what the factory merges with `auto_now`. Without it the factory approves nothing. |
| `<name>.path` | text |  | Where the tickets are: the project key in Jira, the team key in Linear, `owner/repo` on GitHub, GitLab and Gitea, a folder for `file`. When tracker and forge are one connection, the first repo of the route is the default. |
| `<name>.statuses` | entries |  | Your own names for `todo`, `review` and `done`. In Jira and Linear they are statuses, on GitHub, GitLab and Gitea labels. |

## routes

Which tickets go to which repos.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `name` | text |  | What people call this project. Only the panel shows it. |
| `from` | entries | **required** | Where the tickets of this route come from. |
| `from.connection` | text | **required** | Name of a connection to a tracker. |
| `from.path` | text |  | Where the tickets of this route are, instead of the `path` of the connection. So one connection serves several projects. Not for `file`. |
| `from.query` | text |  | An additional filter in the tracker's own language: JQL for Jira, search terms for GitHub, URL parameters for GitLab, an `IssueFilter` as JSON for Linear. |
| `from.labels` | list of text |  | A ticket needs all of these labels. On GitHub, GitLab and Gitea the first one means "to do". |
| `to` | entries | **required** | Where the requests of this route go. |
| `to.connection` | text | **required** | Name of a connection to a forge. |
| `to.repos` | list of text | **required** | The repos that a job of this route may change, as `owner/name`. The plan picks from this list. |
| `to.order` | list of text |  | The same repos in the order in which their requests must be merged. Without it the order of `repos` counts. |
| `pack` | list of text |  | Packs with checks, prompts and policy for the kind of repo: a name from `packs/`, or a folder next to this file. |
| `engine` | text | `builtin` | What writes the change. `exec:command` hands the job to another factory. Our gates, checks and audit still apply. |
| `bots` | list of text |  | Accounts of bots, such as `renovate[bot]` and `dependabot[bot]`, whose open requests in `repos` become jobs when their CI fails. Off when it is missing. The name must be exactly the login on the forge. The factory opens a request of its own with the update and its repair, and never pushes to the branch of the bot. A new major version always waits for a person to merge. |
| `autonomy` | `observe`, `propose`, `shadow`, `auto`, `auto_now` or entries | `propose` | What the factory may do on its own, for all changes or for each change class. `observe` only plans, `propose` opens a request that a person merges, `shadow` also records whether it would have merged, `auto` merges once it has earned that, `auto_now` merges as soon as every check passes. Some classes always stay at `propose`. |
| `close_ticket` | `true` or `false` | `true` | Close the ticket when every request of its job is merged: status `done` with one comment, and open again when the change is taken back. With `false` the ticket stays in the status `review`. |
| `resolve_conflicts` | `true` or `false` | `false` | Solve the merge conflicts of open requests that the factory made, with a merge commit. Every check runs again afterwards, and each attempt is one try of `recover`. |
| `wait_with_conflicts` | `true` or `false` | `false` | Leave a later merge conflict of a finished request to the person who has to merge it. When the request passed every check and the factory may not merge it, a conflict is only noted, with its files: no writer starts and no try of `recover` is used. The button on the page of the job or `proofmill again KEY` solves it, also when no try is left. It works together with `resolve_conflicts` or `auto_mode`, and changes nothing for a request that the factory may merge itself. |
| `keep_both` | list of text |  | Files in which both sides of a merge conflict are kept, such as `CHANGELOG.md`, as exact paths from the root of the repo. When every conflict of a request is in such a file and both sides only added lines, git keeps the lines of the newest base and after them those of the request, and no writer runs. Any other conflict goes to the writer. It works together with `resolve_conflicts` or `auto_mode`, and is empty by default. |
| `hold_overlap` | `true` or `false` | `false` | Let a job wait while an open request of another ticket changes a file or folder of its plan. The job writes nothing, names that request, and starts in a later run once it is merged or closed. Single Markdown files and the files in `features.scheduler.shared` do not count. |
| `orchestrate` | `true` or `false` | `false` | Start a job only when the order that `proofmill order` shows lets it. Tickets that change the same file with code run one after the other: the second one waits until the first one fails, or until its request is merged or closed. A ticket with the label `after:KEY` waits for the merge of KEY. The model of the planner also compares the text of each ticket once with the other open ones. A ticket that needs another one, or wants the same as an older one, waits for it, for 24 hours at most and only with a quote from its text. The label `same:KEY` says by hand that two tickets want the same, and `free:KEY` removes what the model said about KEY. After a merge that changed files of its plan, a waiting ticket gets a new plan before it starts. Fewer jobs then run side by side. It needs `features.audit`, and neither `auto_mode` nor `mode` turns it on. |
| `replace_empty_checks` | `true` or `false` | `false` | Try the acceptance checks of a plan before a writer starts. A check that passes on the base, in an empty folder and with nonsense in every file proves nothing, and after the writer it would hold the merge for a person. So the planner is asked once more to replace each such check or to leave it out. The new plan goes through every rule again, and the first plan stays when the answer changes anything else or still has such a check. A check with `regression: true`, the last check that can fail and a plan that a person wrote or approved stay as they are. It needs `features.tests` and the built-in planner, and neither `auto_mode` nor `mode` turns it on. |
| `reserve_tickets` | `true` or `false` | `false` | Share the project with another factory that has a data folder of its own. Before the planner starts, a job reserves its ticket with a small empty commit under `refs/proofmill/tickets/` in the first repo of `to.repos`. Only one factory gets it, and the other one does nothing for that ticket and looks again in a later round. The owner renews the reservation every 5 minutes, and another factory takes the ticket over after 30 minutes without a renewal. Right before each push, each opening of a request and each merge the factory checks that the ticket is still its own. Turn it on in both factories. It is tested on Gitea, and not proven for GitHub and GitLab. |
| `parallel` | whole number, 1 or more |  | The most jobs of this project that work at the same time, out of the places of `limits.parallel`. It counts only while projects work side by side, see `side_by_side` in `features.scheduler`. Without it, only `limits.parallel` counts. |
| `repeat_stop` | `true` or `false` | `false` | End a job as `failed` when its writer makes a patch again that was refused before, also when only whitespace differs, instead of starting the writer once more. The reason names the earlier try. The ticket stays as it is, and repairs of an open request do not count. |
| `baseline_test` | `true` or `false` | `true` | Give a new project a first test: when a pack finds no test on the main branch of a repo, open one small request that adds one, and let the other tickets of the project wait until a person merged it. Without a test every check of the pack is skipped, and no request merges by itself. A project with tests or with merged requests notices nothing. `false` turns the step off. |
| `repair_main` | `true` or `false` | `false` | Repair the target branch when its checks fail after a merge of the factory: run the failed checks once more, and when they fail again, write one ticket that a job of this project repairs. It works in `run --watch`, for tickets on GitHub, GitLab and Gitea, and without `targets`. |
| `mode` | `dark` |  | `dark` lets the project run without people: it does what `auto_mode` does, and turns on `hold_overlap`, `repeat_stop`, the scenarios and the coverage of the ticket for its jobs, and the breaker and failover for the whole factory. It only counts after an admin turned it on, on the page Automation or with `proofmill dark-on`, and only while every condition is met. Otherwise a person merges, whatever the other switches say. Protected classes wait for a person, or for a second review where `who_decides` says so. Without it the switches of the project count. |
| `auto_mode` | `true` or `false` | `false` | Do everything that the factory can do without a person: solve conflicts, repair the target branch after a merge that broke it, and merge as soon as every check passes. Protected classes still wait for a person, or for a second review where `who_decides` says so. |
| `who_decides` | entries |  | Who decides about a change that otherwise always waits for a person, for each class: `person`, the default of every class, or `second_review`. Then a second and stricter review is asked about each place that gave the change its class, and the factory merges when it says yes to all of them. It counts only while the project merges at once, with `auto_now`, `auto_mode` or `mode: dark`. The classes are `unclassified` and the protected ones. The role `second_reviewer` in `models` gives the review, and without it the usual reviewer. In a file that extends a company file, that one has to set `allow_auto_mode`. |
| `who_decides.factory_policy` | `person` |  | Always `person`: a factory that may change its own rules has none. |
| `who_decides.secrets` | `person` |  | Always `person`: a secret that reached the main branch cannot be taken back. |
| `recover` | whole number, 0 to 5 |  | How often a job of this project may try again after a failure, all steps together. `0` turns it off. Without it, `limits.repair_rounds` counts, which is 3 when nothing is set. |

## features

Switch each feature on or off, choose its provider and set it up. A feature that is not listed is on when it has a builtin provider. A misspelled setting is an error, unless an external provider is listed.

### intake

Reads tickets from the tracker.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `statuses` | entries |  | Your own status names, for each connection. They win over `statuses` of the connection. |

### plan

Turns a ticket into a plan with a scope, a risk class and checks. A plan in the ticket is used as it is.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `model` | text | `planner` | The role below `models` that writes plans. |
| `coverage` | entries |  | Whether each line of the checklist in the ticket needs a check. |
| `coverage.on` | `true` or `false` | `false` | Whether a plan is refused when a `- [ ]` line of the ticket holds the name of no check. The reason is `not covered: <line>`. |
| `graph` | `true` or `false` | `false` | Give the planner `graph.json`, which says which Go packages of the repos import which, also from one repo to another. It reads every Go file of the repos, and it may be incomplete. |

### scheduler

Keeps two jobs out of the same files, also after a crash. Off means that jobs run without leases.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `shared` | list of text |  | Files that several jobs may change at the same time, as paths or patterns such as `api/*.go`. Use it for files that nearly every change extends, together with `resolve_conflicts`. |
| `side_by_side` | `true` or `false` | `false` | Let one round work on all projects at the same time, when there are several. They share the places of `limits.parallel`: a free place goes to the waiting project with the fewest jobs, and `routes[].parallel` is the most that one project gets. With `false` the projects take turns. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |

### sandbox

Runs each job in a container of its own. Off only with the start flag `--unsafe`, and then no job runs, because no other place to run a job exists yet.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `docker` | `docker`, `kubernetes` or `exec:command` for a program of your own. |
| `allow_hosts` | list of text |  | What a worker may reach, as `host`, `*.host` or `host:port`. Without it a worker reaches only its model. |
| `private_ranges` | list of text |  | Networks such as `10.0.0.0/8` in which the names from `allow_hosts` may lie. Private addresses are refused otherwise. |
| `proxy_image` | text | `proofmill:latest` | Image of the outbound proxy. |
| `network` | text | `bridge` | Docker network through which the proxy goes out. |
| `runtime` | `default`, `gvisor` | `default` | `gvisor` adds a second wall around the worker. It must be installed on the machine or the nodes. |
| `namespace` | text | `default` | Kubernetes namespace for the workers. |
| `context` | text |  | Context in the kubeconfig. Without it the current one counts. |
| `kubeconfig` | text |  | Path of the kubeconfig file. |
| `pull_secret` | text |  | Name of the Kubernetes secret for a private image registry. |
| `image` | text |  | Image for a writer without a model. It runs `command`. |
| `command` | list of text |  | Command that writes the change when there is no model. |
| `engine` | entries |  | Settings for the program of `routes[].engine`: `timeout_s`, `call_timeout_s`, `env`, and what the program itself knows. |

### request

Pushes the branch and opens the pull or merge request.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `impact` | `true` or `false` | `false` | Add a line `Impact:` to each request, with the Go packages of the same repo that import a changed one. It is information, and it may be incomplete. |

### tests

Runs the acceptance checks and the tests of the pack. Off means that neither runs.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `images` | entries |  | Other images for the image names in the packs. |
| `together` | `true` or `false` | `false` | When a plan changes several repos, run its acceptance checks once with the patched copies of all of them in `repos/<name>`, before any request opens. A check that fails stops the whole job. Only the provider `builtin` can do it. |
| `scenarios` | `true` or `false` | `false` | Runs the scenarios that `.proofmill/checks.yaml` of the repo lists. Off means that each one is `skipped`. |
| `flaky` | `true` or `false` | `false` | A test command of a pack or of the repo that fails with the change runs three more times with the change and three more times before it. When one of the runs with the change does not fail, the command is `skipped` with the word "flaky", the writer does not have to repair it, and a person has to decide. A command that fails every time stays `failed`. The checks of the plan never run again. Only the provider `builtin` can do it. |
| `mutants` | `true` or `false` | `false` | After the tests passed, the job plants up to 8 small mistakes into the added lines of Go files, one at a time and only in a copy, and runs the checks of the plan against each, all in the time and memory of one check. A flipped comparison is one. The request shows which were killed and which survived, and the reviewer gets those that survived. The evidence is never `failed`. It is `passed` when all were killed and `skipped` otherwise, so that a person has to decide. Only the provider `builtin` can do it. |

### review_agent

A second model reviews the change. It sees the ticket and the diff.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `model` | text | `reviewer` | The role below `models` that reviews. It must use another model than the writer. |
| `unverified` | `true` or `false` | `false` | Mark a finding on a file that is not in the diff as "unverified" in the log. When no serious finding is on a file of the diff, but one is unverified, or when a review that would pass has an unverified finding, the review is `skipped`, so a person has to decide. Only the provider `builtin` can do it. |

### deeper_checks

Runs the policy, plan, manifest, browser and security checks of the packs.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin`, `conftest` or `exec:command` for a program of your own. |
| `images` | entries |  | Other images for the image names in the packs. |

### after_merge

Looks at the target branch after a merge. With `targets` it also watches the release and drafts a revert when it breaks.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `settle_minutes` | number, 0 or more | `10` | Minutes after a merge before a good answer counts. |
| `argocd_token` | text |  | Token for targets of the kind `argocd`. A reference: `env:NAME`, `file:/path` or `exec:command`. A literal secret does not validate. |
| `targets` | entries |  | What to watch for each repo. Without an entry the checks of the merged commit are followed. `repair_main` in the project says whether the factory repairs a broken result. |

### memory

Gives lessons that a person has merged to later jobs.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `repo` | text |  | The repo with the lessons, on the forge of the route. Without it there are no lessons. |
| `learn` | `true` or `false` | `false` | Drafts a lesson for a job of one repo that needed three tries or more and was merged, or that stopped, tests it with three replays with it and three without, and opens a draft request in `repo` only when it helped. A person merges it. Only `run --watch` does so, in a place that no ticket needs. It needs `repo`. |
| `learn_usd_per_day` | number, 0 or more | `2` | US dollars for the replays of `learn` on one day (UTC). They count towards `usd_per_day` too. `0` starts none. |

### gates

Decides who may start and approve, and what may merge alone. Off only with the start flag `--unsafe`.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `policy` | text |  | File with people, roles, approval rules and login, relative to this file. Without it the builtin rules apply, and the panel asks for the password of `panel.login`. |

### audit

Writes the log of all actions as a hash chain. Off only with the start flag `--unsafe`.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | `builtin` or `exec:command` for a program of your own. |
| `otlp` | text |  | Address of an OpenTelemetry collector, such as `http://127.0.0.1:4318`. |

### model_choice

How each role reaches its model: harness, model, access and price.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |
| `provider` | text or list of text | `builtin` | How the roles reach their models. `builtin`: through the API, with a key that the proxy adds. `exec:command`: a program of your own. An extension that is compiled in has a name of its own. |
| `roles` | entries |  | Another provider for single roles, such as `reviewer: builtin`. All other roles use `provider`. |
| `labels` | entries |  | Which entry of `models` writes for a ticket with a label, such as `"skill:docs": docs`. A ticket without such a label uses `writer`. |
| `profiles` | entries |  | Names for the writers that a plan may choose with `profile`, each with a role in `models`, such as `docs: docs-writer`. Without the table no plan can name one. |
| `programs` | list of text |  | Programs of your own that the setup page offers as well, although no role uses them now. |
| `images` | entries |  | Image for each harness. |
| `prices` | entries |  | US dollars for one million tokens of a model. They win over the builtin table. |
| `prices.<name>.input` | number, 0 or more | **required** | Tokens that the model reads. |
| `prices.<name>.output` | number, 0 or more | **required** | Tokens that the model writes. |
| `prices.<name>.cache_read` | number, 0 or more |  | Tokens read from the cache. Without it `input` counts. |
| `prices.<name>.cache_write` | number, 0 or more |  | Tokens written to the cache. Without it `input` counts. |
| `failover` | `true` or `false` | `false` | Failover is off by default. When it is on, a call goes to the next model in `models.<name>.models` after an answer of 500, 502, 503, 504 or 529, after a 429 that names the time at which the limit ends, or when no answer begins within 3 minutes, and never after 400, 401 or 403. A new run starts with the first model of the chain that has no usage limit, and a job waits only when all of them have one. Each call counts at the price of the model that answered, and one that ran out of time at its highest price. It works with the provider `builtin`. The record of the job still names only the first model. |
| `tester` | `true` or `false` | `false` | Whether the role `tester` in `models` writes up to five tests from the ticket before the writer starts. It sees the ticket and the repos before the change, never the plan or the change, and it must use another model than the writer. A test that passes before the change is left out. The others run on the finished change, and the request names each sentence of the ticket whose test fails. A failed one starts no repair, and a person decides about the merge. |

### clarify

Compares the ticket with the repos before a model writes the plan. A term in single backticks, in the title or the text, that stands in no file of the repos of the route stops the job with the reason `open term: <term>`, so that a person defines it or takes it out. A plan in the ticket is not checked. It has no provider.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | `false` | Whether the terms of a ticket are checked. |

### detect

Turns findings into tickets. `proofmill detect --findings FILE` reads a JSON list of findings with `source`, `title` and an optional `body`, and prints the key and the title of the ticket that each one would make. It writes nothing, and it works also while `on` is `false`. `proofmill detect --write` takes no findings: when `on` is `true`, it writes one ticket for a cause that comes back in the jobs of a project, at most one a day. Writing the tickets of `--findings` is not in this version.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | `false` | Whether `proofmill detect --write` may write a ticket. Without it the command writes nothing. |
| `sources` | list of text |  | The sources that a finding may name, such as `lint`. A finding from any other source is refused, and without this list every finding is. |
| `own_problems` | entries |  | For each project, by its name, where `proofmill detect --write` writes a ticket about a cause that stopped or repeated three different jobs in 7 days. A project without an entry gets no ticket. |
| `own_problems.<name>.repo` | text | **required** | The repo that gets the ticket, as `owner/name`, on the tracker connection of the project. It works on GitHub, GitLab and Gitea. |
| `own_problems.<name>.label` | `true` or `false` | `false` | Whether the ticket gets the labels that start work, so that a job takes it: those of the project that reads its tickets from this repo, or else of this project. |

### rollout

The steps of traffic in which a change is released, such as 10, 50 and 100 percent. `proofmill doctor` prints each step and names the mistakes in them. This version moves no traffic and calls no deployment controller. It has no provider.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | `false` | Whether a release goes out in these steps. This version starts nothing, also when it is `true`: it only checks the steps. `true` needs `steps`. |
| `steps` | list of entries |  | The steps in their order. Each share is above the one before, and the last one is 100. They are checked also while `on` is `false`. |
| `steps[].share` | number | **required** | Percent of the traffic that gets the change, above 0 and at most 100. |

### after_labels

Lets a ticket with the label `after:KEY` wait until the ticket KEY is closed or has a merged request. Without this block it is off, and such labels are ignored.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether the feature works. |

### breaker

Thresholds of a breaker for the whole factory, counted over all routes from the audit log. `proofmill doctor` prints one line for each with the count in the window and whether it would trip, also while `on` is `false` and without this block. With `on: true`, a threshold that is reached pauses new jobs. After 15 minutes one job starts as a trial: its request ends the pause, and its failure doubles the wait, up to 6 hours. A stop by a person is stronger and never ends by itself. It has no provider.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | **required** | Whether a threshold that is reached pauses new jobs. Running jobs go on. |
| `window_minutes` | whole number, 1 or more | `60` | How many minutes back from now failures count. |
| `failed_jobs` | whole number, 1 or more | `5` | The breaker trips at so many failed jobs in the window. A job that fails more than once counts once. |
| `broken_mains` | whole number, 1 or more | `2` | The breaker trips at so many main branches in the window that broke after a merge of the factory. The same job and repo count once. |

### incidents

The alerts that fire now. `proofmill incidents` asks one source once and prints the time and the name of each alert. A source that gives no usable answer is printed as unknown. The command only reads: it writes no audit record, creates no ticket and pages nobody. It has no provider.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `on` | `true` or `false` | `false` | Whether `proofmill incidents` asks the source. |
| `source` | text | **required** | The `http` or `https` address that answers a GET with a JSON list of the firing alerts, in the form of Alertmanager, such as `https://alerts.example.com/api/v2/alerts`. It is asked without a token, and a user name or password in the address is refused. |

## models

The roles that a model has, and which one. The usual roles are `planner`, `writer` and `reviewer`. The role `second_reviewer` is for the second review of `who_decides`, and must be no model that writes. A plan may name a profile from `model_choice.profiles`, and then the job uses the role of that profile in place of the writer. Without a name it uses `writer`. A profile adds no provider, key, price or image: its role must stand here. A run that is under way takes a new model for its next job.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `<name>.harness` | `claude-code`, `codex`, `opencode`, `stub` | **required** | The program that drives the model. |
| `<name>.provider` | `anthropic`, `bedrock`, `vertex`, `openai`, `openai-compatible`, `stub` | **required** | Whose API the model server speaks. The harness must know it: Claude Code speaks anthropic, bedrock and vertex, Codex speaks openai and openai-compatible, OpenCode speaks all. |
| `<name>.model` | text | **required** | Name of the model, as the server calls it. The page "Change the models" offers a list of them in the panel: from `GET /v1/models` of `anthropic`, `openai` and `openai-compatible` when `key` is an `env:` variable that is set for the panel, else the models with a known price. A name that is not in the list works too. |
| `<name>.models` | list of text |  | Further models in the order in which failover tries them after `model`, such as `[model-b]`. They belong to the same provider, `url` and `key`. Each needs a known price, and none may be a model of both the reviewer and a writer. `proofmill doctor` prints the chain of each role and names such mistakes. Only `model_choice.failover` puts the list to use. |
| `<name>.url` | text |  | Address of the model server. Needed for `openai-compatible` with its `/v1`, for `bedrock` and for `vertex`; there it also holds the region. |
| `<name>.key` | text |  | The key or login for the model server. The proxy adds it, and the worker never sees it. A reference: `env:NAME`, `file:/path` or `exec:command`. A literal secret does not validate. |
| `<name>.effort` | text |  | How hard the model thinks. Claude Code has `low`, `medium`, `high`, `xhigh` and `max`, and Codex also `ultra`. A way in `model_choice` can have levels of its own. OpenCode takes none, and `proofmill doctor` refuses the setting there. Without it the model uses its default. |

## limits

What the factory may use. A run that is under way takes a new value for its next job. A job that has started keeps the values that it began with.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `parallel` | whole number, 1 or more or `none` | `4` | Jobs at the same time. `none` is no limit: then this machine or cluster must carry every job that waits. With `scale_parallel` it is the most, and the factory starts only as many as `usd_per_day` pays for at `usd_per_job` each, but at least 1. `proofmill doctor` prints the number. |
| `open_requests` | whole number, 1 or more or `none` | `10` | Open requests of the factory in the repos of a route. Above it a job waits, also one that finished its work before a crash. `none` is no limit. |
| `repair_rounds` | whole number, 0 or more | `3` | How often a job may try again after a failure, for every route without a number of its own in `recover`. |
| `usd_per_run` | number, 0 or more or `none` | `5` | US dollars for one job. A job over it is stopped. `none` is no limit. |
| `usd_per_day` | number, 0 or more or `none` | `20` | US dollars for all jobs of a day. `none` is no limit. |
| `usd_per_project_day` | number, 0 or more or `none` | `none` | US dollars for all jobs of one project on one day (UTC). The same amount holds for every project. A project that reaches it starts no new job until 00:00 UTC, and the other projects go on. `none` is no limit. |
| `scale_parallel` | `true` or `false` | `false` | Whether the daily budget lowers the number of jobs at the same time, see `parallel`. It needs `usd_per_job` and never raises a limit. A file that extends another one can turn it on, not off. |
| `usd_per_job` | number |  | US dollars that one job is expected to cost, above 0. Only `scale_parallel` uses it, and without it the number stays at `parallel`. It stops no job: `usd_per_run` does. A file that extends another one cannot lower it. |
| `worker_cpus` | number, 0.1 or more | `1` | CPUs of one worker with a model: the planner, the writer or the reviewer. |
| `worker_memory_mb` | whole number, 256 or more | `1024` | Memory of such a worker in MB. Half of it is the largest size of its `/tmp`. A writer that compiles a big repo needs more than the default. |
| `worker_minutes` | whole number, 1 to 480 | `10` | Minutes after which such a worker is stopped, up to 480. |
| `worker_quiet_minutes` | whole number, 0 to 480 | `0` | Minutes without any output on stderr after which such a worker is stopped as stalled, up to 480. 0 is off. Only the sandboxes `docker` and `kubernetes` apply it. Before you set it, check in one real run that the harness prints its steps to stderr. |
| `check_cpus` | number, 0.1 or more | `2` | CPUs of one check. A job runs up to two checks side by side. |
| `check_memory_mb` | whole number, 256 or more | `2048` | Memory of one check in MB. |
| `check_minutes` | whole number, 1 to 480 | `10` | Minutes after which one check is stopped and counts as failed, up to 480. A large test suite on a busy machine needs more than the default. |
| `transcript_days` | whole number, 0 or more | `14` | Days that the data folder keeps the transcripts of Claude Code. 0 keeps none and removes those that are there. |

## allow_auto_mode

Whether projects may merge without earning it first, with `auto_mode` or the level `auto_now`, and whether `who_decides` may name a second review. In a company file, `true` allows it to the files that extend it; without it they cannot. In a file on its own, `false` forbids it to every project.

## extra_protected_classes

Adds to the built-in protected classes. Nothing here can remove one. A class that you add counts at once for merges, also during a run. A class that you take out counts from the next round.

## panel

The web panel.

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `login` | entries |  | The login with a user name and a password: one person with the role admin. It counts when the policy file names no login server and the panel runs without `--local`. |
| `login.user` | text | `admin` | The user name. The log names this person with it. |
| `login.password` | text |  | The password, at least 12 characters. Without it the first start of the panel makes one, prints it once and keeps a hash of it, and `proofmill panel password` sets another one. A reference: `env:NAME`, `file:/path` or `exec:command`. A literal secret does not validate. |

## External programs

A feature with `exec:command` may have any other setting. The program gets the whole block, without `env`. The router itself reads three of them: `env` (variables for the program, whose values may be references to secrets), `call_timeout_s` (seconds for one call) and `timeout_s` (seconds for the whole job). `proofmill kit guide` explains how to write one.
