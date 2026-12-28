---
name: make-a-task-idempotent
description: Use when an Ansible task reports a change on every run.
---

1. Replace `shell` and `command` with a module if there is one.
2. If there is none, add `creates:` or a `changed_when:` that reads the output.
3. Do not hide a failure with `ignore_errors`; name the accepted case in `failed_when`.
