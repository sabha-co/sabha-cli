BINARY_NAME := sabha
BUILD_DIR := ./bin
MODULE := github.com/sabha-co/sabha-cli
# Sabha compares the connector's version against its minimum, so only a release
# version is ever stamped in: pass VERSION=x.y.z, or keep the source's own.
VERSION ?=
LDFLAGS := -s -w $(if $(VERSION),-X $(MODULE)/internal/version.Version=$(VERSION))

.PHONY: check check-all build test test-race vet fmt fmt-check tidy-check lint clean hooks

check: fmt-check vet tidy-check test

check-all: check lint test-race

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/$(BINARY_NAME)

test:
	go test ./...

test-race:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

fmt-check:
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "Needs gofmt:"; echo "$$files"; exit 1; fi

tidy-check:
	@cp go.mod go.mod.bak; cp go.sum go.sum.bak 2>/dev/null || touch go.sum.bak; \
	go mod tidy; \
	if ! cmp -s go.mod go.mod.bak || ! cmp -s go.sum go.sum.bak; then \
		mv go.mod.bak go.mod; mv go.sum.bak go.sum; echo "go.mod or go.sum is not tidy: run go mod tidy"; exit 1; \
	fi; rm -f go.mod.bak go.sum.bak

lint:
	@command -v golangci-lint >/dev/null || { echo "golangci-lint is not installed: brew install golangci-lint"; exit 1; }
	golangci-lint run

clean:
	rm -rf $(BUILD_DIR)

hooks:
	git config core.hooksPath .githooks
