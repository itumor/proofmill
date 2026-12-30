# OpenAI Codex CLI (Apache-2.0) as a worker. Add the tools that your project's checks need, or start
# from your own image and copy the program into it.
#   docker build -f deploy/harness/codex.Dockerfile -t proofmill-codex:0.180.0 deploy/harness
FROM --platform=$BUILDPLATFORM node:22-alpine AS get
ARG TARGETARCH VERSION=0.180.0
# npm checks the published hash. No install script runs. With the models of OpenAI, Codex runs each
# command through the second program, and it looks for it beside itself.
RUN cd /tmp && npm pack --silent @openai/codex@$VERSION-linux-$([ "$TARGETARCH" = amd64 ] && echo x64 || echo "$TARGETARCH") && \
    mkdir /out && tar -xzf openai-codex-*.tgz -C /out --strip-components=1 && \
    mkdir /bins && find /out -type f \( -name codex -o -name codex-code-mode-host \) -perm -u+x -exec cp {} /bins \; && \
    test -x /bins/codex && test -x /bins/codex-code-mode-host

FROM alpine:3.25
RUN apk add --no-cache bash ca-certificates git ripgrep
COPY --from=get /bins/ /usr/local/bin/
USER 65532:65532
