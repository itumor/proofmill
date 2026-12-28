# OpenCode (MIT) as a worker. Add the tools that your project's checks need, or start from your own
# image and copy the program into it.
#   docker build -f deploy/harness/opencode.Dockerfile -t proofmill-opencode:1.19.6 deploy/harness
FROM --platform=$BUILDPLATFORM node:22-alpine AS get
ARG TARGETARCH VERSION=1.19.6
# npm checks the published hash. No install script runs.
RUN cd /tmp && npm pack --silent opencode-linux-$([ "$TARGETARCH" = amd64 ] && echo x64 || echo "$TARGETARCH")-musl@$VERSION && \
    mkdir /out && tar -xzf opencode-*.tgz -C /out --strip-components=1

FROM alpine:3.25
RUN apk add --no-cache bash ca-certificates git libgcc libstdc++ ripgrep
COPY --from=get /out/bin/opencode /usr/local/bin/opencode
USER 65532:65532
