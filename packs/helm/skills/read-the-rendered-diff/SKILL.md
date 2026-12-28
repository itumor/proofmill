---
name: read-the-rendered-diff
description: Use when you change a Helm template or a value.
---

1. Render before and after: `helm template check <chart>`.
2. Compare both outputs. Every changed line must come from the ticket.
3. Render with each file in `ci/*-values.yaml` too; the factory does the same.
4. A selector, a `volumeClaimTemplates` or a `serviceName` cannot change on an existing object.
