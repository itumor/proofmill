---
name: check-a-page-in-the-browser
description: Use when a change touches HTML, CSS or script that runs in a browser.
---

1. The factory opens every page in a real browser without a network. Script errors, console errors and missing local files fail the change.
2. Keep fonts and libraries in the repo; a file from another host is not there.
3. A test for behaviour goes into `.proofmill/browser/<name>.py` as `check(page, url)` (Playwright). It counts only after a person merged it.
