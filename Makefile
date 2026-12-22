.DEFAULT_GOAL := help
.PHONY: help build test-qemu

help: ## Show available targets
	@echo "Available targets:"
	@awk 'BEGIN {FS = ":.*## "}; /^[a-zA-Z_-]+:.*## / {printf "  %-10s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the ent executable
	go build -o ent .

test-qemu: ## Run the live QEMU integration tests (needs qemu, xorriso, network)
	go test -v -tags=qemu ./...
