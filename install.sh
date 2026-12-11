#!/usr/bin/env bash
# SystemC v3 installer — the one-liner:
#
#   curl -fsSL https://raw.githubusercontent.com/TheRealHyperno/systemcontrol-agent/main/install.sh | bash
#
# SystemC v3 is a single Go binary: no Python, no venv, no dependencies.
# This downloads the release binary for your platform, verifies its sha256,
# and puts a `systemc` command on your PATH. Safe to re-run any time — your
# config, database, memory and workspace (under ~/.config/systemc and
# ~/.local/share/systemc) are never touched.
#
# Flags:
#   --bin DIR    where `systemc` goes            (default: ~/.local/bin)
#   --system     install into /usr/local/bin (may need sudo)
#   --dir DIR    legacy v2 flag: accepted, but v3 keeps data in the XDG
#                paths (~/.config/systemc, ~/.local/share/systemc)
#   --version V  install a specific release tag (default: latest)
#   --main       build from the repo's main branch instead (needs Go 1.25+)
#   --local      install a binary you already built (v3/systemc or v3/dist/)
#   --no-run     only install; print next steps and exit
#   --migrate    after installing, run `systemc import --from ~/.local/share/systemc`
#                to pull settings/history/memory out of a v2 (Python) install
set -euo pipefail

BOLD='\033[1m'; GREEN='\033[0;32m'; YELLOW='\033[0;33m'; RED='\033[0;31m'; NC='\033[0m'
info()  { echo -e "${BOLD}==>${NC} $1"; }
warn()  { echo -e "${YELLOW}==>${NC} $1"; }
error() { echo -e "${RED}==>${NC} $1" >&2; }

REPO_SLUG="TheRealHyperno/systemcontrol-agent"
API="https://api.github.com/repos/${REPO_SLUG}"

BIN_DIR="${HOME}/.local/bin"
FROM_MAIN=0
FROM_LOCAL=0
RUN_HINT=1
PIN_VERSION=""
MIGRATE=0

usage() { sed -n '3,24p' "${BASH_SOURCE[0]:-/dev/null}" 2>/dev/null || true; }

while [ $# -gt 0 ]; do
    case "$1" in
        --bin)      BIN_DIR="$2"; shift 2 ;;
        --system)   BIN_DIR="/usr/local/bin"; shift ;;
        --dir)      warn "--dir is ignored by the v3 installer (data lives in ~/.config/systemc and ~/.local/share/systemc)"; shift 2 ;;
        --version)  PIN_VERSION="$2"; shift 2 ;;
        --main)     FROM_MAIN=1; shift ;;
        --local)    FROM_LOCAL=1; shift ;;
        --migrate)  MIGRATE=1; shift ;;
        --no-run)   RUN_HINT=0; shift ;;
        --help|-h)  usage; exit 0 ;;
        *) error "Unknown flag: $1 (see --help)"; exit 1 ;;
    esac
done

fetch() {   # fetch <url> <outfile>
    if command -v curl >/dev/null 2>&1; then curl -fsSL "$1" -o "$2"
    elif command -v wget >/dev/null 2>&1; then wget -qO "$2" "$1"
    else error "curl or wget is needed to download things."; exit 1; fi
}

# ── 0. Platform ──────────────────────────────────────────────────────────────
OS="$(uname -s)"
ARCH="$(uname -m)"
case "$OS" in
    Linux)  GOOS="linux" ;;
    Darwin) GOOS="darwin" ;;
    *) error "This installer covers Linux and macOS. On Windows, use install.bat
  (or download systemc-windows-amd64.exe from the releases page)."; exit 1 ;;
esac
case "$ARCH" in
    x86_64|amd64)  GOARCH="amd64" ;;
    aarch64|arm64) GOARCH="arm64" ;;
    *) error "Unsupported architecture: $ARCH"; exit 1 ;;
esac
ASSET="systemc-${GOOS}-${GOARCH}"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# ── 1. Get the binary ────────────────────────────────────────────────────────
if [ "$FROM_LOCAL" -eq 1 ]; then
    SELFDIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    for candidate in "$SELFDIR/v3/$ASSET" "$SELFDIR/v3/dist/$ASSET" "$SELFDIR/v3/systemc" "$SELFDIR/systemc"; do
        if [ -x "$candidate" ] && [ -f "$candidate" ]; then SRC_BIN="$candidate"; break; fi
    done
    [ -n "${SRC_BIN:-}" ] || { error "--local needs a built binary next to install.sh (run: cd v3 && go build ./cmd/systemc)"; exit 1; }
    info "Using local binary: $SRC_BIN"
elif [ "$FROM_MAIN" -eq 1 ]; then
    command -v go >/dev/null 2>&1 || { error "--main needs the Go toolchain (https://go.dev/dl). Or drop --main to use a release."; exit 1; }
    command -v git >/dev/null 2>&1 || { error "git is needed for --main."; exit 1; }
    info "Cloning the repo (main branch)..."
    git clone --depth 1 "https://github.com/${REPO_SLUG}.git" "$TMP/clone" >/dev/null 2>&1
    info "Building from source..."
    (cd "$TMP/clone/v3" && go build -o "$TMP/$ASSET" ./cmd/systemc)
    SRC_BIN="$TMP/$ASSET"
else
    info "Finding the latest release..."
    if [ -n "$PIN_VERSION" ]; then
        TAG="$PIN_VERSION"
    else
        fetch "$API/releases/latest" "$TMP/release.json"
        TAG="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$TMP/release.json" | head -1)"
        [ -n "$TAG" ] || { error "Couldn't read the latest release tag from GitHub."; exit 1; }
    fi
    info "Downloading ${ASSET} (${TAG})..."
    fetch "https://github.com/${REPO_SLUG}/releases/download/${TAG}/${ASSET}" "$TMP/$ASSET"
    # sha256 verification (checksums.txt ships with every release)
    if fetch "https://github.com/${REPO_SLUG}/releases/download/${TAG}/checksums.txt" "$TMP/checksums.txt" 2>/dev/null; then
        EXPECTED="$(grep " ${ASSET}\$" "$TMP/checksums.txt" | awk '{print $1}' | head -1 || true)"
        if [ -n "$EXPECTED" ]; then
            if command -v sha256sum >/dev/null 2>&1; then GOT="$(sha256sum "$TMP/$ASSET" | awk '{print $1}')"
            elif command -v shasum >/dev/null 2>&1; then GOT="$(shasum -a 256 "$TMP/$ASSET" | awk '{print $1}')"
            else GOT=""; fi
            if [ -n "$GOT" ] && [ "$GOT" != "$EXPECTED" ]; then
                error "checksum mismatch for ${ASSET} — aborting (got $GOT, want $EXPECTED)"; exit 1
            fi
            info "checksum verified"
        fi
    fi
    SRC_BIN="$TMP/$ASSET"
fi

# ── 2. Install ───────────────────────────────────────────────────────────────
mkdir -p "$BIN_DIR" 2>/dev/null || true
TARGET="$BIN_DIR/systemc"
install_bin() {
    if [ ! -w "$BIN_DIR" ]; then
        info "$BIN_DIR isn't writable — using sudo..."
        sudo mkdir -p "$BIN_DIR"
        sudo install -m 755 "$1" "$TARGET"
    else
        install -m 755 "$1" "$TARGET"
    fi
}
info "Installing $TARGET ..."
install_bin "$SRC_BIN"
"$TARGET" version || { error "the installed binary did not run — please report this"; exit 1; }

# ── 2b. The native panel app (best-effort) ───────────────────────────────────
PANEL_ASSET="systemc-panel-${GOOS}-${GOARCH}"
[ "$GOOS" = "windows" ] && PANEL_ASSET="$PANEL_ASSET.exe"
PANEL_TARGET="$BIN_DIR/systemc-panel"
[ "$GOOS" = "windows" ] && PANEL_TARGET="$PANEL_TARGET.exe"
install_to() {   # install_to <src> <dest>
    if [ ! -w "$BIN_DIR" ]; then
        sudo install -m 755 "$1" "$2"
    else
        install -m 755 "$1" "$2"
    fi
}
if [ "$FROM_LOCAL" -eq 1 ]; then
    PANEL_SRC="$(dirname "$SRC_BIN")/systemc-panel-${GOOS}-${GOARCH}"
    [ -f "$PANEL_SRC" ] || PANEL_SRC="$(dirname "$SRC_BIN")/systemc-panel"
    if [ -f "$PANEL_SRC" ]; then
        install_to "$PANEL_SRC" "$PANEL_TARGET" && info "native panel app installed (systemc panel)"
    fi
elif fetch "https://github.com/${REPO_SLUG}/releases/download/${TAG}/${PANEL_ASSET}" "$TMP/$PANEL_ASSET" 2>/dev/null; then
    install_to "$TMP/$PANEL_ASSET" "$PANEL_TARGET" && info "native panel app installed (systemc panel)"
else
    warn "no native panel asset for this platform — the web panel still works (systemc gui)"
fi

case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *) warn "$BIN_DIR isn't on your PATH yet. Add it with:
      echo 'export PATH=\"$BIN_DIR:\$PATH\"' >> ~/.bashrc && source ~/.bashrc" ;;
esac

# ── 3. Migration from v2, optional ───────────────────────────────────────────
if [ "$MIGRATE" -eq 1 ]; then
    OLD="${HOME}/.local/share/systemc"
    if [ -f "$OLD/.env" ]; then
        info "Importing v2 data from $OLD ..."
        "$TARGET" import --from "$OLD" || warn "import had problems — run 'systemc import --from $OLD' again to retry"
    else
        warn "--migrate: no v2 install found at $OLD"
    fi
fi

# ── 4. Next steps ────────────────────────────────────────────────────────────
echo
info "SystemC v3 is installed."
echo -e "  ${BOLD}systemc setup${NC}   guided first-run (provider, tokens, rate limit)"
echo -e "  ${BOLD}systemc run${NC}     start the daemon (web panel + chat platforms)"
echo -e "  ${BOLD}systemc gui${NC}     open the web control panel"
echo -e "  ${BOLD}systemc tui${NC}     terminal panel        ${BOLD}systemc chat${NC}    chat here"
echo -e "  ${BOLD}systemc update${NC}  self-update (previous binary kept as *.old)"
echo
if [ "$RUN_HINT" -eq 1 ] && [ -t 0 ] && [ -t 1 ]; then
    info "First time? Run:  systemc setup"
    echo "  Migrating from v2? Run:  systemc import --from ~/.local/share/systemc"
fi
