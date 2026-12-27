#!/usr/bin/env bash
# Installs skybridged + skybridge and registers the macOS LaunchDaemon.
# Automatically downloads prebuilt macOS binaries from GitHub Releases if Go is not installed.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: install.sh must be run on macOS"
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
ARCH="$(uname -m)"
if [[ "${ARCH}" == "arm64" ]]; then
  GOARCH="arm64"
else
  GOARCH="amd64"
fi

PREBUILT_DIR="${ROOT_DIR}/dist/darwin-${GOARCH}"
DAEMON_BIN="${PREBUILT_DIR}/skybridged"
CLI_BIN="${PREBUILT_DIR}/skybridge"
RELEASE_URL="https://github.com/imankm86/Skybridge/releases/latest/download/skybridge-darwin-${GOARCH}.tar.gz"

if [[ ! -x "${DAEMON_BIN}" || ! -x "${CLI_BIN}" ]]; then
  mkdir -p "${PREBUILT_DIR}"
  echo "Downloading prebuilt macOS (${GOARCH}) binaries from GitHub Releases..."
  if curl -fsSL "${RELEASE_URL}" | tar -xz -C "${PREBUILT_DIR}"; then
    chmod +x "${DAEMON_BIN}" "${CLI_BIN}"
  elif command -v go >/dev/null 2>&1; then
    echo "Release download unavailable; building SkyBridge binaries for darwin/${GOARCH}..."
    (cd "${ROOT_DIR}" && make "build-darwin-${GOARCH}")
  else
    echo "error: could not download prebuilt binaries from ${RELEASE_URL} and 'go' is not installed."
    exit 1
  fi
fi

echo "Installing binaries to /usr/local/bin (requires sudo)..."
sudo mkdir -p /usr/local/bin /Library/LaunchDaemons
sudo install -m 0755 "${DAEMON_BIN}" /usr/local/bin/skybridged
sudo install -m 0755 "${CLI_BIN}" /usr/local/bin/skybridge
sudo install -m 0644 "${ROOT_DIR}/launchd/com.skybridge.daemon.plist" /Library/LaunchDaemons/com.skybridge.daemon.plist

echo "Starting com.skybridge.daemon LaunchDaemon..."
sudo launchctl bootout system/com.skybridge.daemon 2>/dev/null || true
sudo launchctl bootstrap system /Library/LaunchDaemons/com.skybridge.daemon.plist

sleep 1
echo
skybridge doctor || true
echo
echo "Installed! Run 'skybridge ui' for the control panel, or 'skybridge start' when your iPhone is plugged in."
