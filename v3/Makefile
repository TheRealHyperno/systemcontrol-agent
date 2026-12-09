BINARY := systemc
VERSION := $(shell cat internal/version/version.go | grep 'Version = "' | cut -d'"' -f2)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null)
LDFLAGS := -X github.com/TheRealHyperno/systemc/internal/version.Commit=$(COMMIT)

PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

.PHONY: build test vet all release clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/systemc

test:
	go test ./... -count=1

vet:
	go vet ./...

all: vet test build

# Cross-compile release assets: systemc-<os>-<arch> (+ checksums.txt).
release:
	mkdir -p dist
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		name=$(BINARY)-$${os}-$${arch}; \
		[ "$$os" = "windows" ] && name=$$name.exe; \
		echo "building $$name"; \
		GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/$$name ./cmd/systemc || exit 1; \
	done
	@cd dist && sha256sum $(BINARY)-* > checksums.txt && ls -la

clean:
	rm -rf dist $(BINARY)
