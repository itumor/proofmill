# Quality: 2 plan, 6 tests and fixes, 7 review, 8 deeper checks, all packs

Files: `factory/plan`, `factory/checks`, `packs`, `e2e/judge`, `docs/factory/judge`.

- Whole jobs from a numbered Gitea ticket to a request, for each language pack, with a scripted worker: a good change passes, and a bad one is stopped by exactly the check that should stop it.
- Repair rounds: the feedback reaches the writer, the count is right, the last round ends the job, the CI of the forge counts too.
- Planted defects by a fresh attacker that has not seen the checks: tests that were deleted, skipped or weakened, a test that cannot fail, a change outside the plan, a wrong risk class, a check that lies with its exit code, a plan whose checks prove nothing. Also the attacks with `PROOFMILL_JUDGE_ATTACKS=1`.
- The other side counts as much: good changes that are refused by mistake. At least five ordinary, correct changes for each language pack.
- Review: prove the measurement and the flow with stub models. The quality with a real model stays `UNPROVEN`; there is no key for you.
- `packs settings`, `packs images`, own packs, and every setting, command and claim of `docs/factory/judge/README.md` and `docs/factory/config.md` for your features.
