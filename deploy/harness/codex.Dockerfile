# OpenAI Codex CLI (Apache-2.0) as a worker. Add the tools that your project's checks need, or start
# from your own image and copy the program into it.
#   docker build -f deploy/harness/codex.Dockerfile -t proofmill-codex:0.180.0 deploy/harness
FROM --platform=$BUILDPLATFORM node:22-alpine AS get
ARG TARGETARCH VERSION=0.180.0
# npm checks the published hash. No install script runs.
RUN cd /tmp && npm pack --silent @openai/codex@$VERSION-linux-$([ "$TARGETARCH" = amd64 ] && echo x64 || echo "$TARGETARCH") && \
    mkdir /out && tar -xzf openai-codex-*.tgz -C /out --strip-components=1 && \
    find /out -type f -name codex -perm -u+x -exec cp {} /codex \; && test -x /codex

FROM alpine:3.25
RUN apk add --no-cache bash ca-certificates git ripgrep
COPY --from=get /codex /usr/local/bin/codex
USER 65532:65532
