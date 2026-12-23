.DEFAULT_GOAL := help
.PHONY: help build test test-ent-fast test-ent-integration

help: ## Show available targets
	@echo "Available targets:"
	@awk 'BEGIN {FS = ":.*## "}; /^[a-zA-Z_-]+:.*## / {printf "  %-10s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the ent executable
	go build -o ent .

test: ## Run the Go unit and implementation-boundary tests
	go test ./...

test-ent-fast: build ## Run the fast Ent suite (needs python3)
	./ent tests/fast/main.ent

test-ent-integration: build ## Run the slow QEMU Ent suite (needs qemu, ssh, network)
	./ent tests/integration/main.ent
