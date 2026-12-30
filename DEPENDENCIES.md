# Dependencies

| Package | Version | Licence | Used by | Reason |
|---|---|---|---|---|
| gopkg.in/yaml.v3 | v3.0.1 | MIT and Apache-2.0 | config, tickets | Go has no YAML parser |
| github.com/santhosh-tekuri/jsonschema/v6 | v6.0.3 | Apache-2.0 | contracts, config | Go has no JSON Schema validator; every document is validated at run time |
| github.com/coreos/go-oidc/v3 | v3.22.0 | Apache-2.0, with NOTICE | web panel | Checks login tokens. Checking signatures with own code would be a risk |
| github.com/go-jose/go-jose/v4 | v4.1.8 | Apache-2.0 | go-oidc | Needed by go-oidc |
| golang.org/x/oauth2 | v0.37.0 | BSD-3-Clause | web panel | Login flow. It came with Sortie as an indirect module at the same version and is direct now |
| golang.org/x/text | v0.45.0 | BSD-3-Clause | Sortie, and jsonschema | Error messages |
| jsonschema (Python) | 4.26.0, already on this machine | MIT | `contracts/check.py` only | Second, independent check of the contracts |
| PyYAML (Python) | already on this machine | MIT | `contracts/check.py` only | Reads the example config |

Programs called at run time: `git` 2.41 or later, and `docker` 28 or later or `kubectl`. Harnesses, each a separate program in its own local image: OpenCode 1.19.6 (MIT), Codex CLI 0.180.0 (Apache-2.0); a user can add Claude Code after accepting its commercial terms. For tests only: kind and Helm (Apache-2.0), gVisor 20261228 (Apache-2.0). Test images: `gitea/gitea:1.24-rootless`, `alpine:3.25`, `gitlab/gitlab-ce` 19.6.4 (only with `PROOFMILL_E2E_GITLAB=1`), `otel/opentelemetry-collector:0.142.0`, and Argo CD v3.6.1 in a kind cluster (only with `PROOFMILL_LEARN_KIND=1`).

## Programs of the packs

They run as separate programs in containers without network, pinned by digest in `packs/images.yaml`. Nothing of them is linked or shipped.

| Program | Licence | Reason |
|---|---|---|
| conftest 0.71.1 | Apache-2.0 | policy |
| OpenTofu 1.10.7 | MPL-2.0 | infrastructure plan. Terraform itself is under the BUSL |
| gitleaks 8.30.1 | MIT | secret scan |
| gosec 2.31.0 | Apache-2.0 | security scan for Go |
| bandit 1.9.4 (local image `proofmill/bandit`) | Apache-2.0; its packages: Apache-2.0, MIT, BSD-2-Clause | security scan for Python |
| ansible-lint 0.79.60 image | image MIT, ansible-core GPL-3.0-or-later | Ansible |
| helm 3.17.3 | Apache-2.0 | charts |
| Playwright 1.66.1 (local image `proofmill/browser`) | Apache-2.0; greenlet: MIT and PSF-2.0 | browser test |
| golang, node and python images | BSD-3-Clause, MIT, PSF-2.0 | tests |

`go.sum` also lists modules that only the tests of a dependency use, such as `github.com/dlclark/regexp2`. They are not compiled in.

Everything else in `go.mod` came with Sortie, unchanged: fsnotify, the MCP Go SDK, the Prometheus client, `golang.org/x/{crypto,mod,sys}`, `modernc.org/sqlite` and what they need.

`docs/factory/design/look.sh` takes pictures of the panel with Playwright (Apache-2.0), which whoever works on the look installs in a folder of their own. It is not in `go.mod`, in the program or in an image.

Nothing removed.
