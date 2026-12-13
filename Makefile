CONTRACT_MODULE = github.com/Jaws-Platform/contract
CONTRACT_EXAMPLES = $(shell go list -m -f '{{.Dir}}/examples' $(CONTRACT_MODULE))
CLI = ./bin/jaws-core

.PHONY: demo review test setup contract check-go vulncheck

contract:
	@go mod download $(CONTRACT_MODULE)

setup: contract
	go build -o $(CLI) ./cmd/jaws-core

demo: setup
	@set -eu; work=$$(mktemp -d); trap 'rm -rf "$$work"' EXIT; \
		bash scripts/stage-docs-site.sh "$$work/demo"; \
		$(CLI) preview --platform "$$work/demo/platform" --project "$$work/demo/project" \
		--repository https://github.com/example-org/product-docs --deployment publish \
		--artifact "$$work/demo/artifact" --inventory "$$work/demo/inventory.json"

review: setup
	@$(CLI) validate --platform "$(CONTRACT_EXAMPLES)/platform/platform.hcl" --project "$(CONTRACT_EXAMPLES)/projects"/*.hcl

test: contract
	@sh scripts/check-package-boundaries.sh
	go test $(GO_TEST_FLAGS) ./...

check-go: contract
	@sh scripts/check-gofmt.sh
	go mod tidy -diff
	go mod verify
	go vet ./...

vulncheck: contract
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
