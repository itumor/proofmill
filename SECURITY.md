# Security

## Report a problem

Please do not open a public issue. Use the private report form of the place where this repo is hosted ("Report a vulnerability" on GitHub). Say which version you use, what an attacker needs, and what they get. A small example helps most. You get an answer within seven days.

Only the newest release gets fixes. A problem in Sortie itself, the part below `internal/` and `cmd/`, should also go to [its project](https://github.com/sortie-ai/sortie/security).

## What the factory protects

It assumes that a ticket, a comment, a repo, a CI log and the answer of a model can all be hostile.

| Against | By |
|---|---|
| a stolen key or token | A worker never has one. The proxy adds the model key, and only the router talks to tracker and forge. |
| data that leaves | A worker reaches its model and the hosts you allow, nothing else. |
| a secret that leaves | gitleaks looks at everything that the factory sends to a forge or a tracker, before it is sent. [How it works](#secrets-in-what-is-sent). |
| a change that hides something | The router makes the patch itself, compares it with the plan, looks for secrets and derives the risk class from the change. |
| a change that weakens its own checks | Tests, checks and rules come from the base commit. |
| approving one's own work | The requester, and everybody whom the tracker names as an editor of the ticket, cannot approve. |
| a changed log | Each record holds the hash of the one before. A position that you store elsewhere shows a cut end. |
| high cost | Limits for each job and each day stop a running job. |

[docs/factory/security](docs/factory/security) lists the attacks that were tried, those that worked at first, and the tests that keep them closed.

## Secrets in what is sent

gitleaks looks at every push: the first one, a repair, a solved conflict, a revert and a lesson. It reads each commit that the forge does not have yet, also an older one below the newest, and its message. It also reads the title and the text of each request, each comment on a ticket and each ticket that the factory writes. No setting turns this off, also not `deeper_checks: { on: false }`.

- **When it finds something,** nothing is sent. The job names the rule, the file and the line, and never the value. The writer gets the same words and tries again. A commit with a finding is never pushed, also when a later commit takes the secret out.
- **When it cannot look,** nothing is sent either: the image is missing, the sandbox does not start, or the scan takes too long. The job says why. [How to get the image](docs/factory/connect/README.md#secrets-gitleaks).
- **A false alarm** is allowed only by `.gitleaks.toml` or `.gitleaksignore` on the target branch. A change of these files has the class `factory_policy`, so a person merges it. A comment `gitleaks:allow` has no effect.
- **Old secrets.** The first run of a project looks once at the whole history of each repo. `proofmill doctor` and the page "Setup" of the panel list rule, file and commit. They stop no new change. Revoke these secrets: who has a clone still has them.
- **Its limits.** gitleaks knows many forms of secrets and not all. Its own rules pass over some files, such as lock files and the code of others in `node_modules` and `vendor`. In the history of a repo they also pass over pictures, fonts and documents; in what the factory sends, they do not. Our fixed patterns and the check for the credentials of the factory still look at every change. What a forge or a tracker sends to the factory, such as a CI log, is not looked at by gitleaks before it stands in the log on this machine.

## What it does not protect

- **The machine of the router.** Whoever has a shell as its user can read its secrets. With Docker, the router can do what root can do there.
- **An allowed host.** A worker can send the source to every host in `allow_hosts`, and to its model.
- **Between the repos of one route.** The planner reads all of them, and its words stand in each request.
- **An approver on Gitea or Linear who edits the ticket of somebody else.** These trackers do not say who edited. The page of approvals says so.
- **Code that is made to deceive its own tests.** The tests run in one container with the code. The review and the person who merges are there for that.
- **Against you.** `--unsafe` and `--role` belong to the person who starts the program.

External providers (`exec:`) run with the rights of the factory. Use only programs that you trust.
