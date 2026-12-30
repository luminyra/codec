# Development tasks. Run make help to list targets.
GO ?= go
BENCH ?= .
COUNT ?= 6
COVER_MIN ?= 95
MODULES := . proto
export GOWORK := off

.DEFAULT_GOAL := help
.PHONY: help fmt fmt-check tidy vet fix test race cover bench check clean

define in_modules
	@set -eu; for module in $(MODULES); do echo "== $$module"; (cd "$$module" && $(1)); done
endef

help: ## List the available targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format all Go files
	gofmt -w .

fmt-check: ## Check formatting
	@files="$$(gofmt -l .)" || exit 1; \
	test -z "$$files" || { echo "Run gofmt on:"; echo "$$files"; exit 1; }

TIDY = GOWORK=off $(GO) mod tidy -diff

tidy: ## Verify dependencies and checksums in each module
	$(call in_modules,$(TIDY))

vet: ## Run static analysis
	$(call in_modules,$(GO) vet ./...)

fix: ## Fail if go fix would change a file in any module (the CI gate)
	@test -f go.mod && find . -name go.mod -not -path './.git/*' -exec sh -c ' \
		status=0; for mod do \
			dir=$${mod%/*}; out=$$(cd "$$dir" && $(GO) fix -diff ./...) || status=1; \
			if [ -n "$$out" ]; then printf "%s\n" "$$out"; status=1; fi; \
		done; exit $$status' sh {} +

test: ## Run the tests
	$(call in_modules,$(GO) test -count=1 ./...)

race: ## Run shuffled race tests
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on ./...)

# Race instrumentation on atomic coverage counters slows down Parquet decoding.
cover: race ## Run race tests, then check coverage in each module
	$(call in_modules,$(GO) test -count=1 -shuffle=on -coverpkg=./... -coverprofile=coverage.out ./... && \
	report=$$($(GO) tool cover -func=coverage.out) && \
	printf '%s\n' "$$report" | awk -v min="$(COVER_MIN)" '/^total:/ { print "coverage: " $$NF " (minimum " min "%)"; ok = ($$NF+0 >= min) } END { exit !ok }')

bench: ## Save benchmarks in each module (BENCH=regexp, COUNT=runs)
	$(call in_modules,$(GO) test -run='^$$' -bench='$(BENCH)' -benchmem -count=$(COUNT) ./... > bench.txt && cat bench.txt)


check: fmt-check tidy vet fix cover ## Run repository checks

clean: ## Remove coverage and benchmark output
	$(call in_modules,rm -f coverage.out bench.txt)
