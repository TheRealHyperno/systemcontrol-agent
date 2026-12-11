BINARY := systemc
PANEL := systemc-panel
VERSION := $(shell grep 'Version' internal/version/version.go | cut -d'"' -f2)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null)
LDFLAGS := -X github.com/TheRealHyperno/systemc/internal/version.Commit=$(COMMIT)

CORE_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64
# The native panel needs CGO on linux+darwin; windows is pure Go.
PANEL_PLATFORMS := linux/amd64 linux/arm64 windows/amd64

.PHONY: build panel test vet all release release-panel clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/systemc

# Native desktop panel (Gio). Linux needs: libxkbcommon-x11-devel libXcursor-devel
# libXfixes-devel libX11-devel mesa-libEGL-devel wayland-devel (dnf) or the
# equivalent -dev packages (apt). macOS needs Xcode. Windows needs nothing.
panel:
	CGO_ENABLED=1 go build -ldflags "$(LDFLAGS)" -o $(PANEL) ./cmd/systemc-panel

test:
	go test ./... -count=1

vet:
	go vet ./...

all: vet test build

# Core daemon binaries for every platform (pure Go, CGO off: safe for
# headless servers). macOS panel builds come from the GitHub Actions
# release workflow (needs a macOS SDK).
release:
	mkdir -p dist
	@for platform in $(CORE_PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		name=$(BINARY)-$${os}-$${arch}; \
		[ "$$os" = "windows" ] && name=$$name.exe; \
		echo "building $$name"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/$$name ./cmd/systemc || exit 1; \
	done
	@for platform in $(PANEL_PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		name=$(PANEL)-$${os}-$${arch}; \
		[ "$$os" = "windows" ] && name=$$name.exe; \
		echo "building $$name"; \
		GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/$$name ./cmd/systemc-panel || exit 1; \
	done
	@cd dist && sha256sum $(BINARY)-* $(PANEL)-* > checksums.txt && ls -la

clean:
	rm -rf dist $(BINARY) $(PANEL)
