# What publishing would do

For the owner of the project. **Nothing here has been done.** Each step makes something public or needs an account, so a person does it. Steps 1 to 3 stay on your machine.

## 1. Choose the names

| What | Now | Where to change it |
|---|---|---|
| Name of the product | `proofmill` | `Name` in `embed.go`; the docs and `examples/` name it too. Search first whether somebody else uses it for software |
| Go module | `github.com/sortie-ai/sortie`, the path of the project below it | see the command below. It must change, or `go install` would fetch Sortie |
| Author of the commits | `proofmill <proofmill@localhost>` | the history keeps it; set your own from now on |

```bash
git grep -lz 'github.com/sortie-ai/sortie' -- '*.go' go.mod | xargs -0 perl -pi -e 's{(?<!://)github\.com/sortie-ai/sortie(?=["/\s])}{github.com/OWNER/proofmill}g'
```

After that, `go build ./... && make factory-test`. Later merges from Sortie need the same command on their side first.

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

The script needs git 2.40 or later, and `version` and `appVersion` in `deploy/helm/proofmill/Chart.yaml` must be those of the release. For a later release, change and commit them first.

```bash
git -c gpg.format=ssh -c user.signingkey="$HOME/.ssh/proofmill-release" tag -s v0.1.0 -m "Proofmill 0.1.0"
```

```bash
PROOFMILL_SIGNING_KEY=~/.ssh/proofmill-release scripts/release.sh 0.1.0
```

`dist/` then holds four programs, the chart (`helm install factory proofmill-0.1.0.tgz -f values.yaml` takes it), the licences, `modules.txt`, `SHA256SUMS` and `SHA256SUMS.sig`. Keep the key offline. Publish its public half in the README, so that users can check:

```bash
echo "proofmill-release $(cat proofmill-release.pub)" > allowed && ssh-keygen -Y verify -f allowed -I proofmill-release -n proofmill-release -s SHA256SUMS.sig < SHA256SUMS && sha256sum -c SHA256SUMS
```

## 4. Make it public

| Step | What becomes public | Can it be taken back? |
|---|---|---|
| Create an empty public repo, then `git push <address> main v0.1.0` | the code and its whole history | No. Assume that somebody has a copy after a minute |
| Turn on private reports of vulnerabilities, protected `main`, required checks | settings only | yes |
| Create a release from the tag and attach the files of `dist/` | the programs | The page can go, copies stay |
| `docker buildx build --platform linux/amd64,linux/arm64 -f deploy/Dockerfile --build-arg VERSION=0.1.0 -t <registry>/proofmill:0.1.0 --push .` | the image | A tag can be deleted, pulled copies stay |

The first push starts `.github/workflows/ci.yml`: tests only, with a token that can only read. Sortie's own workflows are in `.github/sortie-workflows`, where GitHub does not run them.

Do not publish the harness images. OpenCode and Codex have licences that allow it, but then you have to keep them up to date for others. Never put Claude Code into a public image: each user accepts its terms.

## 5. Afterwards

- Run the quickstart of the README from the public address on a clean machine.
- Put the real address into the README, step 1 of the quickstart.
- Tell the Sortie project about it, as good manners, and offer the fixes that you made in its files.
