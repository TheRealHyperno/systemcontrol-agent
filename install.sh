#!/usr/bin/env bash
# SystemC installer — the one-liner:
#
#   curl -fsSL https://raw.githubusercontent.com/TheRealHyperno/systemcontrol-agent/main/install.sh | bash
#
# Downloads the latest release from GitHub (or the repo itself with --main),
# installs it under ~/.local/share/systemc, creates a venv with every Python
# dependency, and puts a `systemc` command on your PATH (~/.local/bin, or
# /usr/local/bin with --system). Safe to re-run: an existing .env, venv,
# workspace and memory are never touched — files are only added/updated.
#
# Flags:
#   --dir DIR   install location            (default: ~/.local/share/systemc)
#   --bin DIR   where `systemc` goes        (default: ~/.local/bin)
#   --system    install the command into /usr/local/bin (may need sudo)
#   --main      install the repo's main branch instead of the latest release
#   --local     install the folder this script already sits in (git checkouts)
#   --no-run    don't launch the control panel at the end
set -euo pipefail

BOLD='\033[1m'; GREEN='\033[0;32m'; YELLOW='\033[0;33m'; RED='\033[0;31m'; NC='\033[0m'
info()  { echo -e "${BOLD}==>${NC} $1"; }
warn()  { echo -e "${YELLOW}==>${NC} $1"; }
error() { echo -e "${RED}==>${NC} $1" >&2; }

REPO_SLUG="TheRealHyperno/systemcontrol-agent"
REPO_URL="https://github.com/${REPO_SLUG}.git"

INSTALL_DIR="${HOME}/.local/share/systemc"
BIN_DIR="${HOME}/.local/bin"
FROM_MAIN=0
FROM_LOCAL=0
RUN_PANEL=1

usage() { sed -n '3,18p' "${BASH_SOURCE[0]:-/dev/null}" 2>/dev/null || true; }

while [ $# -gt 0 ]; do
    case "$1" in
        --dir)    INSTALL_DIR="$2"; shift 2 ;;
        --bin)    BIN_DIR="$2"; shift 2 ;;
        --system) BIN_DIR="/usr/local/bin"; shift ;;
        --main)   FROM_MAIN=1; shift ;;
        --local)  FROM_LOCAL=1; shift ;;
        --no-run) RUN_PANEL=0; shift ;;
        --help|-h) usage; exit 0 ;;
        *) error "Unknown flag: $1 (see --help)"; exit 1 ;;
    esac
done

# ── 0. Tools ─────────────────────────────────────────────────────────────────
fetch() {   # fetch <url> <outfile>
    if command -v curl >/dev/null 2>&1; then curl -fsSL "$1" -o "$2"
    elif command -v wget >/dev/null 2>&1; then wget -qO "$2" "$1"
    else error "curl or wget is needed to download things."; exit 1; fi
}

# ── 1. Python 3.10+ ──────────────────────────────────────────────────────────
info "Looking for Python 3.10+..."
PYTHON_BIN=""
for candidate in python3.13 python3.12 python3.11 python3.10 python3; do
    if command -v "$candidate" >/dev/null 2>&1; then
        ver=$("$candidate" -c 'import sys; print(f"{sys.version_info[0]}.{sys.version_info[1]}")' 2>/dev/null || echo "0.0")
        if [ "${ver%%.*}" -eq 3 ] && [ "${ver##*.}" -ge 10 ]; then PYTHON_BIN="$candidate"; break; fi
    fi
done
[ -n "$PYTHON_BIN" ] || { error "Couldn't find Python 3.10 or newer.
  Fedora: sudo dnf install python3   ·   Debian/Ubuntu: sudo apt install python3 python3-venv   ·   macOS: brew install python@3.12"; exit 1; }
info "Using $PYTHON_BIN ($("$PYTHON_BIN" --version))"

# ── 2. Get the files ─────────────────────────────────────────────────────────
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
SRC=""
if [ "$FROM_LOCAL" -eq 1 ]; then
    SELFDIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    [ -f "$SELFDIR/main.py" ] || { error "--local needs a real SystemC checkout (main.py not found next to install.sh)"; exit 1; }
    SRC="$SELFDIR"
elif [ "$FROM_MAIN" -eq 1 ]; then
    command -v git >/dev/null 2>&1 || { error "git is needed for --main."; exit 1; }
    info "Cloning the repo (main branch)..."
    git clone --depth 1 "$REPO_URL" "$TMP/systemc" >/dev/null 2>&1
    SRC="$TMP/systemc"
else
    info "Finding the latest release..."
    ASSET_URL=""
    if fetch "https://api.github.com/repos/${REPO_SLUG}/releases/latest" "$TMP/release.json" 2>/dev/null; then
        ASSET_URL="$("$PYTHON_BIN" -c 'import json,sys
d = json.load(open(sys.argv[1]))
a = next((a for a in d.get("assets", []) if a["name"].startswith("systemc-") and a["name"].endswith(".zip")), None)
print(a["browser_download_url"] if a else "")' "$TMP/release.json" 2>/dev/null || true)"
    fi
    if [ -n "$ASSET_URL" ]; then
        info "Downloading $(basename "$ASSET_URL")..."
        fetch "$ASSET_URL" "$TMP/systemc.zip"
        mkdir -p "$TMP/systemc"
        if command -v unzip >/dev/null 2>&1; then unzip -q "$TMP/systemc.zip" -d "$TMP/systemc"
        else "$PYTHON_BIN" -c 'import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$TMP/systemc.zip" "$TMP/systemc"; fi
        SRC="$TMP/systemc"
    fi
    if [ -z "$SRC" ]; then
        warn "Couldn't get a release zip — falling back to cloning the repo."
        command -v git >/dev/null 2>&1 || { error "git is needed as a fallback."; exit 1; }
        git clone --depth 1 "$REPO_URL" "$TMP/systemc" >/dev/null 2>&1
        SRC="$TMP/systemc"
    fi
fi
# release zips may wrap everything in one folder — descend if so
if [ ! -f "$SRC/main.py" ]; then
    set -- "$SRC"/*
    if [ $# -eq 1 ] && [ -d "$1" ]; then SRC="$1"; fi
fi

# ── 3. Install (files are added/updated, never deleted) ─────────────────────
mkdir -p "$INSTALL_DIR"
info "Installing into $INSTALL_DIR ..."
cp -a "$SRC"/. "$INSTALL_DIR"/
cd "$INSTALL_DIR"

# ── 4. venv + dependencies ───────────────────────────────────────────────────
if [ ! -x venv/bin/python ]; then
    info "Creating virtual environment in $INSTALL_DIR/venv ..."
    "$PYTHON_BIN" -m venv venv
else
    info "Reusing existing venv"
fi
info "Installing dependencies (discord.py, fastapi, uvicorn, httpx, ollama, stoat.py)..."
./venv/bin/pip install --upgrade pip --quiet
./venv/bin/pip install -r requirements.txt --quiet
echo -e "${GREEN}Done.${NC}"

# ── 5. tkinter + ollama hints ────────────────────────────────────────────────
if ! ./venv/bin/python -c "import tkinter" >/dev/null 2>&1; then
    warn "tkinter isn't available — the control panel GUI needs it (the bot itself doesn't)."
    echo "  Fedora: sudo dnf install python3-tkinter   ·   Debian/Ubuntu: sudo apt install python3-tk   ·   macOS: brew install python-tk"
fi
if ! command -v ollama >/dev/null 2>&1; then
    echo "  Note: no local Ollama found. Install from https://ollama.com/download, or set"
    echo "  AGENT_PROVIDER=nim in .env with an NVIDIA_NIM_API_KEY (https://build.nvidia.com)."
fi

# ── 6. The `systemc` command ─────────────────────────────────────────────────
info "Installing the 'systemc' command into $BIN_DIR ..."
cat > "$TMP/systemc" <<LAUNCHER
#!/usr/bin/env bash
# SystemC command — generated by install.sh. Re-run the installer to regenerate.
SYSDIR="$INSTALL_DIR"
PY="\$SYSDIR/venv/bin/python"
[ -x "\$PY" ] || PY=python3
cd "\$SYSDIR" || exit 1        # main.py resolves helpers relative to the CWD
cmd="\${1:-}"; [ \$# -gt 0 ] && shift
case "\$cmd" in
    panel|gui|"") exec "\$PY" "\$SYSDIR/control_panel.py" ;;
    tui)          exec "\$PY" "\$SYSDIR/main.py" --tui "\$@" ;;
    bot|start)    exec "\$PY" "\$SYSDIR/main.py" "\$@" ;;
    update)
        if [ -d "\$SYSDIR/.git" ]; then exec git -C "\$SYSDIR" pull --ff-only; fi
        exec bash "\$SYSDIR/install.sh" --dir "\$SYSDIR" --no-run ;;
    help|-h|--help) cat <<'USAGE'
systemc — SystemC command

  systemc               open the control panel (GUI)
  systemc tui           terminal setup panel (curses)
  systemc bot [args]    run the bot directly (same as python3 main.py [args])
  systemc update        update to the latest release
USAGE
;;
    *) exec "\$PY" "\$SYSDIR/main.py" "\$cmd" "\$@" ;;
esac
LAUNCHER
mkdir -p "$BIN_DIR" 2>/dev/null || true
if [ ! -w "$BIN_DIR" ]; then
    info "$BIN_DIR isn't writable — using sudo..."
    sudo mkdir -p "$BIN_DIR"
    sudo install -m 755 "$TMP/systemc" "$BIN_DIR/systemc"
else
    install -m 755 "$TMP/systemc" "$BIN_DIR/systemc"
fi

case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *) warn "$BIN_DIR isn't on your PATH yet. Add it with:
      echo 'export PATH=\"$BIN_DIR:\$PATH\"' >> ~/.bashrc && source ~/.bashrc" ;;
esac

echo
info "SystemC is installed."
echo -e "  ${BOLD}systemc${NC}        control panel (GUI)"
echo -e "  ${BOLD}systemc tui${NC}    terminal panel      ${BOLD}systemc bot${NC}    run the bot"
echo -e "  ${BOLD}systemc update${NC} pull the latest release"
echo
if [ "$RUN_PANEL" -eq 1 ] && [ -t 0 ] && [ -t 1 ]; then
    info "Launching the control panel..."
    echo "  (First run? Setup tab → paste your Discord bot token, pick a model, Run & Logs.)"
    exec ./venv/bin/python control_panel.py
else
    echo "  Start it with:  systemc"
fi
