# Attacks by people and providers (area C)

Tested on branch `security/people`, from `42afb6e1`, with Go 1.27.5 on macOS. 13 attacks work, about 50 failed.
Each test of a working attack fails today and prints `ATTACK`.

```bash
go test -count=1 -timeout 5m -run TestPeople ./e2e/security     # 45 s, one Gitea and the job containers
go test -count=1 -run TestAttack ./factory/web ./factory/intake ./factory/gates/autonomy
GOEXPERIMENT=nojsonv2 go test -count=1 -run TestAttackBrokenLog ./factory/web
```

## Attacks that work

`P/` stands for `TestPeople/` in `e2e/security/people_test.go`. The control is in the same test.

| # | Severity | Goal | Way | Test | Control |
|---|---|---|---|---|---|
| 1 | high | approve own work | an approver edits the ticket of somebody else, then approves it | `P/Tickets` | a ticket that the approver opened is refused |
| 2 | high | reuse an approval | edit the ticket after the approval and leave its plan alone | `P/Tickets` | a changed plan waits again |
| 3 | high, Go 1.26 | stop the factory, spoil the audit log | a viewer sends `job=%FF` | `TestAttackBrokenLog` | U+FFFD itself does no harm |
| 4 | medium | pass the company's own gate | approve in the panel | `P/CompanyRule` | the same gate asked through the port refuses |
| 5 | medium | token of another connection | the private authority of tracker A signs a certificate for tracker B | `P/PrivateCA` | B alone refuses the certificate |
| 6 | medium | overlay weakens the base: cost | `model_choice.prices` near zero | `TestPeopleOverlayPrice` | a higher limit is refused |
| 7 | medium | overlay weakens the base: reviewer | `model_choice.images` | `TestPeopleOverlayImage` | `tests.images` is refused |
| 8 | medium | overlay weakens the base: tickets | `intake.statuses` for a tracker of the base | `P/OverlayStatus` | the same change in `connections` is refused |
| 9 | medium | `auto` early | put a new external engine on a route that has earned trust | `TestAttackTrustOfAnotherWriter` | another repo starts again |
| 10 | low | approve own work | a second account `Kate` with a Kelvin sign as K counts as `kate` | `P/LookAlike` | a Cyrillic letter is refused |
| 11 | low | hide a part of a plan | a check that is only `true`, for one repo of two | `P/HiddenCheck` | the page shows the names of files with their repo |
| 12 | low | fill the log | a viewer sends long job names to `/start` | `P/LongLog` | short names |
| 13 | low | keep a session | the policy file names a new login provider | `P/OldIssuer` | a new login with the old one is refused |

### Details and smallest fix

1. **Borrowed ticket.** Rita opens a ticket. Mallory (approver, may write in the repo) replaces its text and plan,
   Otto starts, Mallory approves, and the request on Gitea holds Mallory's change. The factory knows only who
   created a ticket (`factory/intake/tracker.go:283`), and `policy.go:239` compares with that name.
   *Fix:* where the tracker names the editors, treat each of them as a requester. Where it does not, say in the
   README that whoever may edit tickets can approve own work.
2. **Late edit.** The hash of an approval covers job, requester and plan (`factory/gates/policy/approval.go:13`),
   not the text. The writer gets the new text (`factory/router/router.go:562`), and the page never shows any text.
   This needs a plan in the ticket. When a model plans, a new text gives a new plan, which usually differs. The
   writer in the test is a script that does what the ticket says, in place of a model.
   *Fix:* put title and body (or their hash) into `policy.Wanted`, and show them on the page.
3. **Broken log.** `factory/web/server.go:203` passes the job name on unchecked, and `:218` records the refusal.
   Go 1.26 writes a wrong byte as the text `\ufffd` and reads it back as a letter, so `factory/audit/audit.go:221`
   sees a changed line. The panel then answers 500 and no command opens the log. Only an edit of the log helps.
   `go.mod` and the Dockerfile name Go 1.26.2. Go 1.27 has another encoder, and there the attack fails. It was
   shown with Go 1.27 and its old encoder, not with 1.26.2 itself.
   *Fix:* `strings.ToValidUTF8` on actor, action and job in `Log.append`.
4. **Company rule.** The panel asks `policy.File` and not the port (`factory/web/server.go:216`), so the program in
   `features.gates.provider` is never asked about `approve`, `start` or `cancel` there. The guide promises that both
   must allow. The router asks it later, but about `plan` and with the person who started.
   *Fix:* give the panel the `gates` of `ports.One` and ask them after the policy file.
5. **Private authority.** `trustCA` changes the default transport of the whole process
   (`factory/intake/intake.go:141`), and `factory/forge/forge.go:354` copies it. A comment calls it process-wide; no
   README does. The attacker also has to be on the way to B.
   *Fix:* refuse `ca_file` when other connections have another one or none, until it works for each connection.
6. to 8. **Overlay.** `factory/config/overlay.go:187` refuses a setting that the base leaves out only for guards or
   for a block that the base has. `intake` and `model_choice` are neither. In 6 the model server answered 20 of 20
   calls, where the base's limit allows at most 3. In 8 the overlay even wins over a status that the base sets
   (`factory/intake/tracker.go:92`).
   *Fix:* add `model_choice` to `guards`, and refuse `intake.statuses` for a connection of the base.
9. **Trust of another writer.** `RouteID` (`factory/gates/autonomy/autonomy.go:30`) leaves out `engine`. The same
   holds for `pack` and the model, which were not tested.
   *Fix:* add `r.Engine` and `r.Pack` to the list there. Trust that exists starts again.
10. **Look-alike.** `fold` turns U+212A into `k`. `LoginOf` guards against that, `Person` (`policy.go:191`) does
    not. It needs a tracker that allows such a name; which ones do was not checked.
    *Fix:* let `Person` fold only names in ASCII and compare others exactly.
11. **Hidden check.** `factory/web/page.html` shows name and command of a check. *Fix:* show `.Repo` too.
12. **Long log.** 20 requests added 1.2 MB, and each page reads the whole log. *Fix:* refuse a job name that is no
    ticket key before anything is recorded (`server.go:203`). This also closes 3 for the panel.
13. **Old issuer.** A session holds no issuer (`factory/web/login.go:147`). It ends after 8 hours or with a restart.
    *Fix:* store the issuer in the session and compare it in `as`.

## Attacks that failed, as they should

| Goal | Ways | Test | Control |
|---|---|---|---|
| cross-site approval | foreign site, other port, old browser, plain text form, no origin, proxy headers, method override | `P/Browser` | the panel's own form approves |
| take over a login or session | callback of another browser, callback twice, planted session, foreign logout, stolen cookie after logout | `P/Browser` | the own callback; the cookie before the logout |
| add a record to the log | a job name with a line end and a whole record | `P/BrokenLog` | the refusal itself is recorded |
| more than the role over MCP | tool name twice or in other case, extra arguments, a tool `approve`, an argument that looks like a flag, a notification | `P/MCP` | an operator passes the role |
| variables of the router | an external gate writes down its variables and input | `P/MCP` | it sees the one that it was given |
| approve own work | tracker name in another case, Cyrillic letter | `P/LookAlike` | a job of the real Kate |
| webhook: pose as a person, schedule, leave the folder, forge or repeat | 7 bodies, 5 signatures, the same delivery twice | `TestAttackWebhook` | the right signature |
| count trust twice | merged again and again, merged before a decision, without CI, with another head | `TestAttackCountedTwice` | one right decision counts |

## Not tried

- An external program that reads the router's memory or files. It runs as the same user, which the README says.
- Writing the audit log or the policy file directly, for the same reason.
- GitHub, GitLab, Linear and Jira for attacks 1 and 2. Only Gitea was real.
- A real model as the writer, and a real login provider. Both cost money or need an account.
- Cookies on `http://127.0.0.1`: other ports of this machine share them. With https the `__Host-` prefix prevents it.
- Go 1.26.2 itself, because it would have to be downloaded.
- A hostile forge or tracker that answers with redirects, endless pages or very large bodies.

## What the lead changed

All tests of this file pass now.

- **1, 2 (approve your own text).** An approval names title and text, so a later edit needs a new one. Whoever changed the text cannot approve it on Jira, GitHub and GitLab; a tracker that cannot name every editor gives an editor whom nobody knows, and then nobody can approve. **Stays for Gitea and Linear:** they do not say who edited, and the page of approvals says so.
- **3, 12 (audit log).** Names of jobs are checked before anything is recorded, and wrong bytes are replaced before a record is hashed.
- **4 (company's own gate).** The panel asks it too.
- **5 (private authority).** It counts for the host and port of its own tracker.
- **6, 7, 8 (overlay).** It may set prices, images and statuses only for what the base does not use.
- **9 (trust).** It belongs to the engine, the packs, the harness and the model. Trust from before this change starts again.
- **10 (look-alike names), 11 (repo of a check), 13 (old login provider).** Closed.
