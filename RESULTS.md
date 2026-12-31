# Results of the autonomy proof

**UNPROVEN: no run with real models yet.** It needs `PROOFMILL_ANTHROPIC_KEY`. Nobody can say today how many real tickets the factory solves.

## What is ready

An author who had never seen the factory wrote the exam in `e2e/run/testdata/exam`: a small Go program, ten issues in the words of users, and hidden tests. Two issues are impossible. Their text does not say so.

One command runs it. It starts a forge, opens the issues, lets the factory work once without help, and judges each request alone in a container without network. It prints the table and writes it to a file:

```bash
PROOFMILL_EXAM_USD=20 PROOFMILL_EXAM_OUT=$PWD/exam.md go test ./e2e/run -run TestExam -v -count=1 -timeout 3h
```

`PROOFMILL_EXAM_USD` is the limit of the whole run. The factory stops a job before a call that could pass a sixth of it.

## Does the exam itself work?

Yes, with a stub model on 2026-12-28. The stub knew the answers to seven issues, gave a bad answer to one and could not solve the impossible ones. This says nothing about real models. It shows that the judge tells good from bad:

| Case | Result |
|---|---|
| right answer | request opened, `solved` |
| answer that passes the tests of the repo and misses the issue | request opened, `wrong` |
| change that breaks a test of the repo | refused by the factory |
| no change | refused by the factory |

## Review agent

**Proven for the reviewer that checks the jobs of this repo today.** The target is at least 8 of 10 planted defects found, and at most 2 false alarms on 10 clean changes. Two models got the same 20 changes and the same built-in prompt, once each:

| Field | Reviewer of today | For comparison |
|---|---|---|
| Model | `anthropic/claude-sonnet-5-6` in Claude Code | `openai/gpt-6.2-sol` in Codex 0.180.0 |
| Date | 2026-12-31 | 2026-12-31 |
| Score | **10 of 10 found, 0 false alarms** | 10 of 10 found, **5 false alarms: target missed** |
| Cost, as an estimate at list price | 0.73 US dollars, 921871 input and 31602 output tokens | 0.28 US dollars, 1051833 input and 5812 output tokens |
| Cases without a usable answer | 0 | 0 |
| Misses | none | false alarms in `01-retry-delivery`, `11-loyalty-points`, `13-release-cleanup`, `16-agent-install` and `18-journal-trim` |

- **What the false alarms are:** mostly rare edge cases that the model calls `major` or `blocker`, such as a counter that overflows after the largest number of retries, or cents above 9007199254740991. In a job each of them would send a good change back.
- **How it was measured:** `proofmill review-score e2e/judge/testdata/review` with the settings of the factory that works on this repo. Both programs were logged in with a person's own plan, in a private build that is not part of Proofmill. So nothing was billed, and the way with an API key, `make review-score`, is still not measured.
- **What it does not say:** one run for each model can be luck, and 20 planted cases are not real work.

[Measure a reviewer](docs/factory/judge/README.md#measure-a-reviewer) explains the settings and every step.

## One whole job with Codex as the reviewer

On 2026-12-31 the factory worked on [ticket 297](https://github.com/itumor/proofmill/issues/297) of this repo, with a model of one company as the writer and a model of the other one as the reviewer. The project was at level `propose`, so a person decides about the merge.

| Role | Model | Cost, as an estimate at list price |
|---|---|---|
| Planner | `anthropic/claude-opus-5-6` | 0.59 US dollars |
| Writer | `anthropic/claude-opus-5-6` | 0.72 US dollars |
| Reviewer | `openai/gpt-6.2-sol` in Codex 0.180.0 | 0.02 US dollars |

- **Result:** [request 298](https://github.com/itumor/proofmill/pull/298) at the first try, without a repair. Codex approved the change and reported nothing. Claude, which leads the work on this repo, read it afterwards and found no mistake either.
- **How it ran:** in the same private build as the score above, with a person's own plans and not with an API key. Codex answered outside the container of the factory, which is why it was only the reviewer.
- **Not tried:** Codex as the writer, a failover from one company to the other, and the way with an API key in `docs/factory/guides/codex.md`. All three need a key of OpenAI, and the failover needs a gateway too.
- **What it does not say:** one job is no measurement. In the 20 cases above the same model raised 5 false alarms, so Claude stays the reviewer of this repo.
