# Usage from the root of the repository: make -C deploy <target>
IMAGE ?= proofmill:latest
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty 2>/dev/null || echo dev))
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%d)

.PHONY: image
image: ## Build the image with the router and the proxy
	docker build -f Dockerfile -t $(IMAGE) --build-arg VERSION="$(VERSION)" --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) ..

.PHONY: harness
harness: ## Build the images of the open source harnesses
	docker build -f harness/opencode.Dockerfile -t proofmill-opencode:1.19.6 harness
	docker build -f harness/codex.Dockerfile -t proofmill-codex:0.180.0 harness
