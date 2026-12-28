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
