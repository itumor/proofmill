.PHONY: test demo demo-clean

test: ## all tests; needs Go, git and Docker
	go vet ./...
	go test -count=1 ./...

demo: ## one ticket to one request on a local Gitea that keeps running
	PROOFMILL_KEEP=1 go test -count=1 -v -run 'TestSkeleton/ticket' ./e2e

demo-clean: ## remove the Gitea containers that demo started
	docker ps -aq --filter label=proofmill.test=1 | xargs -r docker rm -f -v
