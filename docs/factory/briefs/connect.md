# Proofmill Connect: trackers and forges

You are the **Connect** session of Proofmill, Phase 2. Work in your own worktree of `~/proofmill`, on your branch.

Read first: `WORKSTREAMS.md` (binding rules, folders, way of working, hand-back format), `DECISIONS.md`, `STATUS.md`, `factory/ports/ports.go`, `factory/router/router.go`, `factory/forge/gitea.go`, `factory/intake/file.go`, `e2e/skeleton_test.go`, `contracts/intake.json`, `contracts/forge.json`. Sortie's own tracker and SCM adapters (`internal/tracker`, `internal/scm` and neighbours) are in the repo: reuse them where they fit.

**You own:** features 1, 5, 15, 16 and jobs across repos. Folders: `factory/intake`, `factory/forge`, `e2e/connect`, `docs/factory/connect`.

**Build and prove (each proof automated, each with a control that must fail):**
1. Queue intake: Jira Cloud and Data Center, GitHub Issues, GitLab Issues, Linear, requests from bots, a schedule, a webhook. Polling alone must be enough. *Proof:* the same event delivered three times creates one job.
2. Feature 5, opening requests: GitHub, GitLab and Gitea. The router checks the patch for secrets, size and scope, then pushes and opens the request with the evidence. Finish `State` and `Merge` for Gitea ("not built yet") and build them for the others. Merge must refuse when the head commit is not the one that was judged. *Proof:* a fake secret and a file outside the plan's scope are refused, judged by what is on the forge.
3. Feature 15, own GitLab: self-managed including the free edition, GitHub Enterprise Server, custom CA, nested groups, custom ports. *Proof:* a full job against a GitLab CE container you start (pin the image, name and label it as `WORKSTREAMS.md` says, port on 127.0.0.1, about 4 GB memory, stop it when the test ends). Use a throwaway token and certificate made inside that container.
4. Feature 16, Jira Data Center: REST v2, personal access token, paging, configurable status names. *Proof:* contract tests written from Atlassian's public API documentation (cite the pages). A real server is `UNPROVEN` until the user gives one.
5. Any tracker works with any forge, and one ticket can change several repos: linked requests, a declared merge order, one job. Known gap: the plan of a file ticket covers only the first repo.

GitHub, Linear and Jira Cloud: use recorded or documented API shapes against a local stub, and say so. A live test needs a `PROOFMILL_` variable; none is set, so mark live runs `UNPROVEN` and name the variable.

**Done when** every item is `proven`, `failed` or `UNPROVEN` with a command that shows it, off switches are tested, `make factory-test` and `python3 contracts/check.py` are green, everything is committed on your branch, and `docs/factory/connect/HANDBACK.md` exists. End with the hand-back as your last message.
