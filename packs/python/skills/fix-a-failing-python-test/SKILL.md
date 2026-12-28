---
name: fix-a-failing-python-test
description: Use when a Python test fails and you have to find the cause.
---

1. Run only that test: `python3 -m unittest pkg.test_x.Case.test_y -v` or `pytest path::test_y`.
2. Read the traceback from the bottom up to the first line of this repo.
3. Print or assert the value you believe in before you change code.
4. Change the code, not the test. Existing tests are restored before judging.
5. Run the whole suite.
