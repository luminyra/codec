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
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "$$files"; exit 1; fi

ifeq ($(GOWORK),off)
TIDY = $(GO) mod tidy -diff
else
TIDY = python3 "$(CURDIR)/scripts/check-tidy.py" "$(GO)"
endif

tidy: ## Verify dependencies and checksums in each module
	$(call in_modules,$(TIDY))

vet: ## Run static analysis
	$(call in_modules,$(GO) vet ./...)

fix: ## Fail if go fix would change a file in any module (the CI gate)
	@status=0; for mod in $$(find . -name go.mod -not -path './.git/*' | sort); do \
		dir=$$(dirname "$$mod"); out=$$(cd "$$dir" && $(GO) fix -diff ./...); \
		if [ -n "$$out" ]; then printf '%s\n' "$$out"; status=1; fi; \
	done; exit $$status

test: ## Run the tests
	$(call in_modules,$(GO) test -count=1 ./...)

race: ## Run shuffled race tests
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on ./...)

cover: ## Check coverage separately in each module
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on -coverpkg=./... -coverprofile=coverage.out ./... && \
	$(GO) tool cover -func=coverage.out | awk -v min="$(COVER_MIN)" '/^total:/ { print "coverage: " $$NF; exit !($$NF+0 >= min) }')

bench: ## Save benchmarks in each module (BENCH=regexp, COUNT=runs)
	$(call in_modules,$(GO) test -run='^$$' -bench='$(BENCH)' -benchmem -count=$(COUNT) ./... > bench.txt && cat bench.txt)


check: fmt-check tidy vet fix cover ## Run repository checks

clean: ## Remove coverage and benchmark output
	$(call in_modules,rm -f coverage.out bench.txt)
