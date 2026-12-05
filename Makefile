VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)
GO ?= go

.PHONY: build test race vet fmt fmt-check check config-check run clean

build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/devproxy ./cmd/devproxy

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

fmt-check:
	test -z "$$(gofmt -l cmd internal)"

config-check: build
	@tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; cp config.example.toml "$$tmp"; chmod 600 "$$tmp"; ./bin/devproxy check -config "$$tmp"

check: fmt-check vet test config-check

run:
	$(GO) run ./cmd/devproxy run -config config.toml

clean:
	rm -rf bin
