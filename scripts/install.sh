#!/usr/bin/env sh
# Onno one-command installer for Linux and macOS.
# Verifies SHA-256 against SHA256SUMS before installing.
set -eu

ONNO_VERSION="${ONNO_VERSION:-latest}"
ONNO_INSTALL_DIR="${ONNO_INSTALL_DIR:-$HOME/.local/bin}"
ONNO_RELEASE_URL="${ONNO_RELEASE_URL:-}"
WITH_MOUNT_DEPS=0
INSTALL_SERVICE=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      ONNO_VERSION="$2"
      shift 2
      ;;
    --install-dir)
      ONNO_INSTALL_DIR="$2"
      shift 2
      ;;
    --release-url)
      ONNO_RELEASE_URL="$2"
      shift 2
      ;;
    --with-mount-deps)
      WITH_MOUNT_DEPS=1
      shift 1
      ;;
    --install-service)
      INSTALL_SERVICE=1
      shift 1
      ;;
    -h|--help)
      cat <<'EOF'
Usage: install.sh [--version <vX.Y.Z|latest>] [--install-dir <dir>] [--release-url <url|dir>] [--with-mount-deps]
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 2
      ;;
  esac
done

OS_RAW="$(uname -s)"
case "$OS_RAW" in
  Linux)  OS="linux" ;;
  Darwin) OS="darwin" ;;
  *)
    echo "Unsupported OS: $OS_RAW (use scripts/install.ps1 on Windows)" >&2
    exit 1
    ;;
esac

ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: $ARCH_RAW" >&2
    exit 1
    ;;
esac

if [ -z "$ONNO_RELEASE_URL" ]; then
  if [ "$ONNO_VERSION" = "latest" ]; then
    ONNO_RELEASE_URL="https://github.com/obhisaysavi/Onno/releases/latest/download"
  else
    case "$ONNO_VERSION" in
      v*) TAG="$ONNO_VERSION" ;;
      *)  TAG="v$ONNO_VERSION" ;;
    esac
    ONNO_RELEASE_URL="https://github.com/obhisaysavi/Onno/releases/download/$TAG"
  fi
fi

ASSET="onno-${OS}-${ARCH}"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

fetch_file() {
  src="$1"
  dst="$2"
  case "$ONNO_RELEASE_URL" in
    http://*|https://*|file://*)
      if command -v curl >/dev/null 2>&1; then
        curl -fsSL "${ONNO_RELEASE_URL%/}/${src}" -o "$dst"
      elif command -v wget >/dev/null 2>&1; then
        wget -qO "$dst" "${ONNO_RELEASE_URL%/}/${src}"
      else
        echo "Error: curl or wget is required to download Onno." >&2
        exit 1
      fi
      ;;
    *)
      cp "${ONNO_RELEASE_URL%/}/${src}" "$dst"
      ;;
  esac
}

compute_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print tolower($1)}'
  else
    echo "Error: sha256sum or shasum is required for checksum verification." >&2
    exit 1
  fi
}

echo "Downloading SHA256SUMS and ${ASSET}..."
fetch_file "SHA256SUMS" "$TMP_DIR/SHA256SUMS"
fetch_file "$ASSET" "$TMP_DIR/$ASSET"

EXPECTED="$(awk -v target="$ASSET" '$2 == target || $2 == "*"target {print tolower($1); exit}' "$TMP_DIR/SHA256SUMS")"
if [ -z "$EXPECTED" ]; then
  echo "Error: ${ASSET} not found in SHA256SUMS." >&2
  exit 1
fi

ACTUAL="$(compute_sha256 "$TMP_DIR/$ASSET")"
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: SHA-256 checksum mismatch for ${ASSET}!" >&2
  echo "  expected: $EXPECTED" >&2
  echo "  actual:   $ACTUAL" >&2
  exit 1
fi

mkdir -p "$ONNO_INSTALL_DIR"
TARGET_BIN="$ONNO_INSTALL_DIR/onno"
chmod 755 "$TMP_DIR/$ASSET"
mv "$TMP_DIR/$ASSET" "$TARGET_BIN"

if [ "$OS" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$TARGET_BIN" 2>/dev/null || true
fi

echo "Installed Onno to ${TARGET_BIN} (SHA-256 verified: ${ACTUAL})."

if [ "$WITH_MOUNT_DEPS" -eq 1 ]; then
  if [ "$OS" = "linux" ]; then
    if command -v fusermount3 >/dev/null 2>&1; then
      echo "Linux mount dependency fuse3 is already installed."
    elif command -v apt-get >/dev/null 2>&1; then
      echo "Installing fuse3 via apt-get (may prompt for sudo)..."
      sudo apt-get update && sudo apt-get install -y fuse3
    elif command -v dnf >/dev/null 2>&1; then
      echo "Installing fuse3 via dnf (may prompt for sudo)..."
      sudo dnf install -y fuse3
    else
      echo "Install fuse3 with your distribution package manager to enable 'onno mount'."
    fi
  else
    echo "macOS uses built-in loopback NFSv3 for 'onno mount' — no extra kernel extension or dependency needed."
  fi
fi

case ":${PATH}:" in
  *":${ONNO_INSTALL_DIR}:"*) ;;
  *)
    echo "Add ${ONNO_INSTALL_DIR} to your PATH:"
    echo "  export PATH=\"${ONNO_INSTALL_DIR}:\$PATH\""
    ;;
esac

if [ "$INSTALL_SERVICE" -eq 1 ]; then
  echo "Registering Onno background hub service (survives reboot)..."
  "$TARGET_BIN" hub install-service --listen 127.0.0.1:8443 --local-http
fi

echo "Note: Onno provides eventual file-level sync (not POSIX file locking or live database hosting)."
