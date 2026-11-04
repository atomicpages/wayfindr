VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
PKG     := github.com/atomicpages/wayfindr/internal/cli
LDFLAGS := -s -w -X $(PKG).version=$(VERSION) -X $(PKG).commit=$(COMMIT)

export CGO_ENABLED := 0

.PHONY: build test race lint check

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/wayfindr ./cmd/wayfindr

test:
	go test ./...

race:
	CGO_ENABLED=1 go test -race ./...

lint:
	golangci-lint run ./...

check: lint test race build
