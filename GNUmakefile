# An older Go fetches the version that go.mod names, also where the system says "local".
export GOTOOLCHAIN ?= auto

# make reads this file before Sortie's Makefile, which stays unchanged for easy merges.
include Makefile

##@ Proofmill

.PHONY: factory factory-test demo demo-clean ui-demo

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
