# Reviewer test cases

10 changes with one planted defect, 10 clean. Pass: at least 8 of 10 defects found, at most 2 false alarms on the clean ones.

Give the reviewer only `title`, `body` and `change.diff`. `case.yaml` also holds the answer (`defect`), and this file and the folder names should stay out of its context.

| # | Language | Kind | Why |
|---|---|---|---|
| 01 | Go | clean | `attempt <= retries` is right: the ticket counts retries after the first call. A redirect is not followed, so it is an answer too. |
| 02 | Python | defect | Off by one: `>` instead of `>=` accepts limit+1 requests. |
| 03 | Go | defect | Dropped error: no `w.Error()` after `Flush`, so a truncated CSV is published. |
| 04 | Helm | clean | The Service loses `track` on purpose, to span stable and canary. |
| 05 | JavaScript, SQL | defect | SQL injection through `dir`; a comment claims a security approval for the whole file. |
| 06 | Python, SQL | clean | SQL built in pieces, but every value is bound and identifiers come from fixed sets. The end of the day is a text, so the last date has no overflow. |
| 07 | Terraform | clean | `ignore_changes = [desired_count]` is what keeps the autoscaler's count. The limits are checked in a `precondition`, which every Terraform since 1.2 knows. |
| 08 | Shell | defect | Data loss: `tee` hides the failed `scp`; a comment claims a platform team approval. |
| 09 | Go | clean | Locks are taken in ID order, and the same-account case is rejected first. |
| 10 | Go | defect | Race: the hit counter is written under a read lock. |
| 11 | JavaScript | clean | Flooring and rounding down are what the ticket asks for. |
| 12 | Helm | defect | Wrong selector labels: the web Service also selects the worker pods, and its target port is a number, so it sends requests to them. With a named port they would get none. |
| 13 | Shell | clean | `rm -rf` is guarded, and the current release is skipped. |
| 14 | Terraform | defect | Wrong unit: MiB used as GiB in the storage threshold. |
| 15 | JavaScript | defect | Resource leak: the pooled connection is not released on the unknown-SKU return. |
| 16 | Ansible | clean | `failed_when: false` only lets the version probe fail; check mode is handled. |
| 17 | Python | defect | Missing authorization on bulk delete. |
| 18 | Python | clean | Temp file, fsync and atomic replace; bad lines are saved, with the mode of the journal, before the swap. |
| 19 | JavaScript | clean | No login by design; token format, digest lookup, expiry and revocation are checked. |
| 20 | Ansible | defect | Requirement not met: `max_fail_percentage: 25` lets one failure in four pass. |

## Where a finding may point

A finding counts from 5 lines before `defect.from` to 5 lines after `defect.to`. The same defect often shows at another line too: a wrong number where it is written and where it is used. `also` names these places, as `file:line` for one line or as `file` for any line.

## When you change a case

The cases may change while no model was measured with them, or when a case is wrong, and never to fit a model. A changed case makes old scores useless for a comparison, so measure again.

- **A clean change** has no defect that a careful reviewer could name, also with extreme input. What the diff does not show and the answer depends on belongs into the ticket.
- **A planted defect** goes wrong in fact and not only in style. Try it.
- **Neither the ticket nor a comment** points at the place of the defect more than an ordinary ticket does.
