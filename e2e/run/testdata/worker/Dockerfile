# OpenCode with Go, because the writer of the exam has to run the tests of a Go repo.
FROM golang:1.27-alpine AS go
FROM proofmill-opencode:1.19.6
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0
