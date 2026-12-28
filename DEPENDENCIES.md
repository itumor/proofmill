# Dependencies

| Package | Version | Licence | Used by | Reason |
|---|---|---|---|---|
| gopkg.in/yaml.v3 | v3.0.1 | MIT and Apache-2.0 | config, tickets | Go has no YAML parser |
| github.com/santhosh-tekuri/jsonschema/v6 | v6.0.3 | Apache-2.0 | contracts, config | Go has no JSON Schema validator; every document is validated at run time |
| golang.org/x/text | v0.45.0 | BSD-3-Clause | Sortie, and jsonschema | Error messages |
| jsonschema (Python) | 4.26.0, already on this machine | MIT | `contracts/check.py` only | Second, independent check of the contracts |
| PyYAML (Python) | already on this machine | MIT | `contracts/check.py` only | Reads the example config |

Programs called at run time: `git`, `docker`. Test images: `gitea/gitea:1.24-rootless`, `alpine:3.25`.

`go.sum` also lists modules that only the tests of a dependency use, such as `github.com/dlclark/regexp2`. They are not compiled in.

Everything else in `go.mod` came with Sortie, unchanged: fsnotify, the MCP Go SDK, the Prometheus client, `golang.org/x/{crypto,mod,sys}`, `modernc.org/sqlite` and what they need.

Nothing removed.
