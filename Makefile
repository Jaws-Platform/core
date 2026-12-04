EXAMPLE = examples/docs-site
CONTRACT_EXAMPLES = third_party/contract/examples
CLI = ./bin/jaws-core

.PHONY: demo review test setup contract check-go vulncheck

contract:
	@git submodule status -- third_party/contract | grep -q '^ ' || git submodule update --init --checkout -- third_party/contract

setup: contract
	go build -o $(CLI) ./cmd/jaws-core

demo: setup
	@$(CLI) preview \
		--platform $(CONTRACT_EXAMPLES)/platform/platform.hcl --project $(CONTRACT_EXAMPLES)/projects/docs.hcl \
		--repository https://github.com/example-org/product-docs --deployment publish \
		--artifact $(EXAMPLE)/artifact --inventory $(EXAMPLE)/inventory.json

review: setup
	@$(CLI) validate --platform $(CONTRACT_EXAMPLES)/platform/platform.hcl --project $(CONTRACT_EXAMPLES)/projects/*.hcl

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
