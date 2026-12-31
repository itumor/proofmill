# What publishing would do

For the owner of the project. The source is public at `github.com/itumor/proofmill` with its whole history. **Nothing else is:** there is no release, no tag, no signed file and no image. Each of them makes something public or needs an account, so a person decides it.

## What only the owner can do

In this order. The rest of the page has the commands.

1. **Decide whether it is time.** [STATUS.md](../../../STATUS.md) says what is not proven yet, first of all how good real models are.
2. **Choose the version,** for example `0.1.0`. Join the changelog entries with the command in [step 3](#3-build-the-release), then write the version and the date into `CHANGELOG.md` and the version into `Chart.yaml`.
3. **Choose where the image goes:** the registry, the account, the name, and that everybody may pull it.
4. **Make the signing key,** keep it offline, and publish its public half.
5. **Protect `main` and the tags `v*`** in the settings of the repo. On 2026-12-30 `main` was not protected.
6. **Look at the Go version** in `go.mod` and `deploy/Dockerfile`, and run `govulncheck ./...`. A release is built with exactly that version.
7. **Tag, build, push the image and create the release:** steps 3 and 4.

## 1. Choose the names

| What | Now | Where to change it |
|---|---|---|
| Name of the product | `proofmill` | `Name` in `embed.go`; the docs and `examples/` name it too. Search first whether somebody else uses it for software |
| Go module | `github.com/itumor/proofmill`, changed from the path of Sortie | the command below shows how it was done; use it again when the address changes |
| Address and version of the image | open; `proofmill:latest` is only a local name | the Compose file and the values of the chart, before the tag, see [step 3](#3-build-the-release) |
| Author of Proofmill's own commits | `proofmill <proofmill@localhost>` | the history keeps it; set your own from now on |

This command changes the files in place, so commit your work first and read `git diff` after it:

```bash
git grep -lz 'github.com/sortie-ai/sortie' -- '*.go' go.mod | xargs -0 perl -pi -e 's{(?<!://)github\.com/sortie-ai/sortie(?=["/\s])}{github.com/OWNER/proofmill}g'
```

The same path stands in `tools/qualify/go.mod`, `default.mk`, `.golangci.yml` and `tests/scripts/protocol-pin.sh`. After that, `go build ./... && make factory-test`. Later merges from Sortie need the same change on their side first.

## 2. Look at what would become visible

```bash
git log --format='%an <%ae>' | sort -u
```

```bash
docker run --rm --network none -v "$PWD:/repo:ro" ghcr.io/gitleaks/gitleaks:v8.30.1 git --redact --no-banner /repo
```

On 2026-12-28 this named 46 places. All of them are in test data of Sortie, which is public already, and none is in a commit of Proofmill. Look only at what is new.

The history also holds the working papers: `STATUS.md`, `DECISIONS.md`, `WORKSTREAMS.md`, the briefs and hand-backs, and the attack reports. They name test containers and no person or company.

## 3. Build the release

```bash
ssh-keygen -t ed25519 -f ~/.ssh/proofmill-release -C proofmill-release
```

Each change left its changelog entry as a file in `changelog.d/`. This command moves them into `[Unreleased]` of `CHANGELOG.md`.
Read the result, give it the version and the date, and commit it before the tag:

```bash
sh scripts/changelog.sh
```

The release script needs git 2.40 or later, and `version` and `appVersion` in `deploy/helm/proofmill/Chart.yaml` must be those of the release. For a later release, change and commit them first.

Before the tag, put the address of the image into the files that users take: `image` and `version` in `deploy/helm/proofmill/values.yaml`, and the default of `PROOFMILL_IMAGE` and `PROOFMILL_VERSION` in `deploy/compose.yaml`. Until then both name `proofmill:latest`, which exists only where somebody built it. After that, somebody who builds the image with `make -C deploy image` has to name `proofmill:latest` in `.env` or `values.yaml`, so say so in the guide.

```bash
git -c gpg.format=ssh -c user.signingkey="$HOME/.ssh/proofmill-release" tag -s v0.1.0 -m "Proofmill 0.1.0"
```

```bash
PROOFMILL_SIGNING_KEY=~/.ssh/proofmill-release scripts/release.sh 0.1.0
```

`dist/` then holds four programs, the chart (`helm install factory proofmill-0.1.0.tgz -f values.yaml` takes it), the licences, `modules.txt` with every Go module inside, `SHA256SUMS` and `SHA256SUMS.sig`. Keep the key offline. Publish its public half in the README, so that users can check:

```bash
echo "proofmill-release $(cat proofmill-release.pub)" > allowed && ssh-keygen -Y verify -f allowed -I proofmill-release -n proofmill-release -s SHA256SUMS.sig < SHA256SUMS && sha256sum -c SHA256SUMS
```

## 4. Make it public

| Step | What becomes public | Can it be taken back? |
|---|---|---|
| `git push origin v0.1.0` | the tag; the code is public already | No. Assume that somebody has a copy after a minute |
| Protect `main` and the tags `v*`, with required checks | settings only | yes |
| Create a release from the tag and attach the files of `dist/` | the programs | The page can go, copies stay |
| `docker buildx build --platform linux/amd64,linux/arm64 -f deploy/Dockerfile --build-arg VERSION=0.1.0 --build-arg COMMIT=$(git rev-parse HEAD) --build-arg DATE=$(date -u +%Y-%m-%d) --sbom=true --provenance=mode=max -t <registry>/proofmill:0.1.0 --push .` | the image | A tag can be deleted, pulled copies stay |

No workflow makes a release: `scripts/release.sh` runs on the machine of the owner, where the key is. `.github/workflows/ci.yml` only tests, with a token that can only read. Sortie's own workflows are in `.github/sortie-workflows`, where GitHub does not run them.

Do not publish the harness images. OpenCode and Codex have licences that allow it, but then you have to keep them up to date for others. Never put Claude Code into a public image: each user accepts its terms.

## 5. Afterwards

- In the README, fill in the placeholders of "Without a build" and take out the words "draft" and "No release exists yet".
- Run the quickstart of the README from the public address on a clean machine.
- Tell the Sortie project about it, as good manners, and offer the fixes that you made in its files.
