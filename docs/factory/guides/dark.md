# Dark, a project that runs without people

A dark project goes from the ticket to the closed ticket without anybody looking, and goes back to a person by itself
when its results get worse. It does what [auto mode](auto-mode.md) does, with more protection around it and an end
that needs nobody. It is off by default.

> **The risk:** as in auto mode, nobody looks at a change before it is on the main branch. The numbers say how good the
> last 30 days were, not whether the next change is right.

## Before you turn it on

1. Set up everything that [auto mode](auto-mode.md#what-to-set-up-first) needs.
2. Let the project work with a person or in auto mode until its numbers are good. The conditions are the eight of
   [`proofmill dark check`](auto-mode.md#what-to-set-up-first), and the page Automation lists every one that is still open,
   with what to do about it. The numbers need 20 merged tickets that began in the last 30 days, 20 of them merged at least
   7 days ago. `not known` counts as open.
3. Give each project its own name. The log knows the numbers by the name, so two projects with the same one stay with a
   person.
4. Decide who looks when it ends. A project that fell back waits for a person from then on.

## Turn it on

**On the page:** open **Setup** in the panel, press **Automation** beside the project, and tick **Run without people, as
long as the results are good**. The box can only be ticked when every condition is met. The review says what happens
without a person, and needs an extra tick. Only an admin can save.

**In the file:** two steps, because the file alone is not enough.

```yaml
routes:
  - name: Web shop
    from: { connection: code, labels: [factory] }
    to: { connection: code, repos: [acme/shop] }
    mode: dark
```

```bash
proofmill --role admin dark-on "Web shop"
```

The command names every open condition and then changes nothing. A project without a name is called as the page
Setup shows it, such as `code to acme/shop`.

As long as no admin has turned it on, or a condition is open, a project with `mode: dark` works as `propose`: a person
merges, also when `auto_mode: true` or `autonomy: auto_now` stands beside it. `proofmill doctor` lists it as a problem
and says why, and so do the page Automation and the first page of the panel.

Requests that are open when you turn it on stay with a person. That is so each time an admin turns it on again.

## What it turns on

| What | Setting that it covers | For |
|---|---|---|
| Everything of auto mode: try again, solve conflicts, repair the main branch, merge, close the ticket | `auto_mode` | the project, while it is dark |
| A job waits while an open request changes the same files | `hold_overlap` | the project |
| A job ends when it makes a refused change again | `repeat_stop` | the project |
| The scenarios of the repo run | `features.tests.scenarios` | the project |
| Each line of the checklist in a ticket needs a check | `features.plan.coverage` | the project |
| The [breaker](auto-mode.md#breaker-for-the-whole-factory) | `features.breaker.on` | the whole factory |
| Another model takes over after an outage, when the role has further models | `features.model_choice.failover` | the whole factory |

All but the first stay on as long as `mode: dark` stands in the file, also after the project fell back. The file cannot
turn them off beside it. `dark check` counts the scenarios as on when the file says `mode: dark` and `features.tests` is on.

## What still waits for a person

The same as in auto mode: deleting data or infrastructure, identity and access, network exposure, secrets, changes of a
production database, the policy of the factory itself, the configuration of the CI, your own `extra_protected_classes`,
and a change that the factory cannot place. The dark alone changes nothing about them. An admin can choose
`who_decides: { data_deletion: second_review }` for a class, but never for secrets and the policy of the factory, see
[Let a second review decide](auto-mode.md#let-a-second-review-decide). While the project is not dark, a person merges
these changes too. So do a job with several requests, a repo without a CI, a branch that somebody else
changed, and a plan that your policy file sends to a person.

## When it ends by itself

The factory asks for every condition again whenever it reads its settings, which includes the moment before each merge.
When one is not met any more:

- The factory still asks for the checks of the main branch after its last merge.
- Nothing merges without a person from that moment on. Running jobs go on to their end and open a request.
- The log gets the record `dark.off` with each condition and its number, and the output of `run` says the same.
- `doctor`, the page Automation and the first page of the panel say why.
- It stays like this when the number is good again, and after a restart. An admin turns it on again with **Turn dark on**
  on the page Automation or with `dark-on`, and only when every condition is met.

The permission ends too when somebody takes `mode: dark` out of the file, and when the project gets another repo, label
or connection. Putting the old line back does not bring it back.

The factory writes the end down when it looks: with `run`, `run --watch`, `autonomy`, a saved change on a page, and
before each merge. A line that you take out by hand and put back before that changes nothing, and neither does a number
that is low only between two looks.

**A quiet month ends it too.** With fewer than 20 merged tickets in the last 30 days nobody knows the numbers any more.

A broken main branch is not the end of the dark. Then merging stops until the branch is green again, as in
[auto mode](auto-mode.md#after-a-merge-that-broke-the-main-branch).

## Turn it off

Take the tick away on the page, or `mode: dark` out of the file. It counts at once for merges. The single switches and
`auto_mode` count again as they stand, so look at them first: with `auto_mode: true` the factory goes on merging.

To stop everything at once, press **Stop** or run `proofmill stop`.

## What to check afterwards

- **The log:** `dark.on` says which admin turned it on. `dark.off` says what ended it.
- **`proofmill doctor`:** no line `asks for mode: dark`.
- **The first page of the panel:** what merged without a person, and what waits for one.
