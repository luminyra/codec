# Development tasks. Run make help to list targets.
GO ?= go
BENCH ?= .
COUNT ?= 6
COVER_MIN ?= 95
MODULES := . proto
export GOWORK := off

.DEFAULT_GOAL := help
.PHONY: help fmt fmt-check tidy vet fix test race cover bench examples check clean

define in_modules
	@set -eu; for module in $(MODULES); do echo "== $$module"; (cd "$$module" && $(1)); done
endef

help: ## List the available targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format all Go files
	gofmt -w .

fmt-check: ## Check formatting
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "$$files"; exit 1; fi

# go mod tidy resolves modules independently of go.work. During workspace
# development, verify the submodules against the same local root as the tests.
tidy: ## Verify dependencies and checksums in each module
	@set -eu; root=$$(pwd); tmp=$$(mktemp -d); trap 'rm -r "$$tmp"' EXIT; \
	for module in $(MODULES); do (cd "$$module"; \
		if [ "$$module" = . ] || [ "$(GOWORK)" = off ]; then \
			$(GO) mod tidy -diff; \
		else \
			cp go.mod "$$tmp/check.mod"; cp go.sum "$$tmp/check.sum"; \
			GOWORK=off $(GO) mod edit -modfile="$$tmp/check.mod" "-replace=github.com/luminyra/codec@v0.2.0=$$root"; \
			GOWORK=off $(GO) mod tidy -modfile="$$tmp/check.mod" -diff; \
		fi); done

vet: ## Run static analysis
	$(call in_modules,$(GO) vet ./...)

fix: ## Show suggested Go modernizations
	$(call in_modules,$(GO) fix -diff ./...)

test: ## Run the tests
	$(call in_modules,$(GO) test -count=1 ./...)

race: ## Run shuffled race tests
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on ./...)

cover: ## Check coverage separately in each module
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on -coverpkg=./... -coverprofile=coverage.out ./... && \
	$(GO) tool cover -func=coverage.out | awk -v min="$(COVER_MIN)" '/^total:/ { print "coverage: " $$NF; exit !($$NF+0 >= min) }')

bench: ## Save benchmarks in each module (BENCH=regexp, COUNT=runs)
	$(call in_modules,$(GO) test -run='^$$' -bench='$(BENCH)' -benchmem -count=$(COUNT) ./... > bench.txt && cat bench.txt)

examples: ## Run executable format examples
	$(call in_modules,$(GO) test -v -count=1 -run='^Example' ./...)

check: fmt-check tidy vet cover examples ## Run repository checks

clean: ## Remove coverage and benchmark output
	$(call in_modules,rm -f coverage.out bench.txt)
