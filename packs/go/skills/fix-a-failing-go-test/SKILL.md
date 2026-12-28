---
name: fix-a-failing-go-test
description: Use when a Go test fails and you have to find the cause.
---

1. Run only the failing test: `go test ./pkg -run '^TestName$' -count=1 -v`.
2. Read the first failure, not the last one.
3. If it depends on order or time, run it with `-count=20` and look for shared state.
4. Change the code, not the test. Existing tests are restored before judging.
5. Run the whole package, then `go vet ./...`.
