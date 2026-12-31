# An older Go fetches the version that go.mod names, also where the system says "local".
export GOTOOLCHAIN ?= auto

# make reads this file before Sortie's Makefile, which stays unchanged for easy merges.
include Makefile

##@ Proofmill

.PHONY: factory factory-test demo demo-clean ui-demo review-score

factory: ## Build bin/proofmill
	CGO_ENABLED=0 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o bin/proofmill ./cmd/sortie

factory-test: ## Test the factory itself; needs Go, git and Docker
	$(GO) vet ./cmd/sortie ./packs ./factory/... ./internal/agent/factoryjob ./e2e/...
	$(GO) test -count=1 -timeout 30m ./packs ./factory/... ./internal/agent/factoryjob ./e2e/...

demo: ## One ticket to one request on a local Gitea that keeps running
	PROOFMILL_KEEP=1 $(GO) test -count=1 -v -run 'TestSkeleton/ticket' ./e2e

ui-demo: ## The web panel with sample jobs on http://127.0.0.1:8470; Ctrl+C ends it. WHO=otto@example.com logs in somebody else
	$(GO) run ./e2e/govern/uidemo --as "$(or $(WHO),paula@example.com)"

demo-clean: ## Remove the Gitea containers that demo started
	docker ps -aq --filter label=proofmill.demo=1 | xargs -r docker rm -f -v

# The images have a tag of their own, so that a factory on the same machine keeps the proxy it runs with.
# With CONFIG the images of that file are used as they are.
review-score: export PROOFMILL_IMAGE ?= $(if $(CONFIG),proofmill:latest,proofmill:review-score)
review-score: ## Measure the reviewer with 20 changes; needs Docker and PROOFMILL_ANTHROPIC_KEY, costs money. CONFIG=factory.yaml measures the reviewer of that file, SECOND=1 the second review with 14 changes
ifeq ($(CONFIG),)
	@test -n "$$PROOFMILL_ANTHROPIC_KEY" || { echo "Set PROOFMILL_ANTHROPIC_KEY, the key for the model, in this shell first. No model was called."; exit 1; }
	$(MAKE) -C deploy image IMAGE=$(PROOFMILL_IMAGE)
	docker image inspect proofmill-opencode:1.19.6 >/dev/null 2>&1 || $(MAKE) -C deploy harness
endif
	$(MAKE) factory
	bin/proofmill --config "$(or $(CONFIG),e2e/judge/reviewer.yaml)" --data bin/review-score review-score $(if $(SECOND),--second e2e/judge/testdata/second-review,e2e/judge/testdata/review)
