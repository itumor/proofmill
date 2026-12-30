# The one image of the factory: router and proxy. Build it from the root of the repository:
#   docker build -f deploy/Dockerfile -t proofmill:latest .
FROM --platform=$BUILDPLATFORM golang:1.26.2-bookworm AS build
ARG TARGETOS TARGETARCH VERSION=dev COMMIT=unknown DATE=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags osusergo,netgo \
    -ldflags "-s -w -X main.Version=$VERSION -X main.Commit=$COMMIT -X main.Date=$DATE" -o /proofmill ./cmd/sortie

# git makes clones and patches. The docker and kubectl commands start sandboxes, one of them is enough.
FROM alpine:3.25
ARG VERSION=dev COMMIT=unknown
LABEL org.opencontainers.image.title=proofmill org.opencontainers.image.source=https://github.com/itumor/proofmill \
      org.opencontainers.image.licenses=Apache-2.0 org.opencontainers.image.version=$VERSION org.opencontainers.image.revision=$COMMIT
RUN apk add --no-cache ca-certificates git docker-cli kubectl && install -d -m 0700 -o 65532 -g 65532 /data
COPY LICENSE NOTICE THIRD_PARTY_LICENSES.txt /usr/share/licenses/proofmill/
COPY deploy/proxy.yaml /etc/proofmill/proxy.yaml
COPY --from=build /proofmill /usr/local/bin/proofmill
ENV HOME=/tmp
WORKDIR /factory
USER 65532:65532
ENTRYPOINT ["proofmill"]
CMD ["--config", "/factory/factory.yaml", "--data", "/data", "run"]
