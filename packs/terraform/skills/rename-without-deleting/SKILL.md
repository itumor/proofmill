---
name: rename-without-deleting
description: Use when a Terraform or OpenTofu resource gets another name or moves into a module.
---

1. Add `moved { from = old.address, to = new.address }` in the same change.
2. The factory compares the plan of the base with the plan of the change. An address that is gone counts as deleted.
3. So a rename needs the risk class `data_deletion` and a person, also with a `moved` block: the check cannot see the real state.
