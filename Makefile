GO ?= go
VERSION ?= 0.1.0-dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X wherare/internal/buildinfo.Version=$(VERSION) \
	-X wherare/internal/buildinfo.Commit=$(COMMIT) \
	-X wherare/internal/buildinfo.Date=$(DATE)

.PHONY: build test race vet fmt build-linux build-windows build-darwin clean

build:
	mkdir -p bin
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/wherare ./cmd/wherare

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

build-linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/wherare-linux-amd64 ./cmd/wherare

build-windows:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/wherare-windows-amd64.exe ./cmd/wherare

build-darwin:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/wherare-darwin-amd64 ./cmd/wherare

clean:
	rm -rf bin dist
