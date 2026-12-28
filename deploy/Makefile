# Usage from the root of the repository: make -C deploy <target>
IMAGE ?= proofmill:latest

.PHONY: image
image: ## Build the image with the router and the proxy
	docker build -f Dockerfile -t $(IMAGE) --label proofmill.ws=run ..

.PHONY: harness
harness: ## Build the images of the open source harnesses
	docker build -f harness/opencode.Dockerfile -t proofmill-opencode:1.19.6 harness
	docker build -f harness/codex.Dockerfile -t proofmill-codex:0.180.0 harness
