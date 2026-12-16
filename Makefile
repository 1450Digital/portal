MODULE  := github.com/1450digital/portal
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.Date=$(DATE)

TARGETS := darwin/arm64 darwin/amd64 linux/arm64 linux/amd64

.PHONY: all build test lint fmt cross app-install app-dev app-build clean

all: lint test build

## build: compile portal for this machine into bin/
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/portal ./cmd/portal

## test: run Go tests with the race detector
test:
	go test -race -timeout 25m ./...

## lint: go vet + gofmt check (fails if anything is unformatted)
lint:
	go vet ./...
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

## fmt: format all Go code
fmt:
	gofmt -w .

## cross: static binaries for every supported target, SHA256SUMS and install.sh into dist/
cross:
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		echo "→ $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o dist/portal_$${os}_$${arch} ./cmd/portal || exit 1; \
	done
	@cd dist && (command -v sha256sum >/dev/null && sha256sum portal_* || shasum -a 256 portal_*) > SHA256SUMS
	@cp scripts/install.sh dist/install.sh

## app-install: install desktop app dependencies
app-install:
	cd app && npm install

## app-dev: run the desktop app with hot reload
app-dev:
	cd app && npm run tauri dev

## app-build: build the desktop app bundle
app-build:
	cd app && npm run tauri build

clean:
	rm -rf bin dist app/dist app/src-tauri/target
