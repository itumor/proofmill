# Usage from the root of the repository: make -C deploy <target>
IMAGE ?= proofmill:latest

.PHONY: image
image: ## Build the image with the router and the proxy
	docker build -f Dockerfile -t $(IMAGE) --label proofmill.ws=run ..
