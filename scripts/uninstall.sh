#!/usr/bin/env bash
# Cleanly removes the SkyBridge LaunchDaemon, pf rules, socket, and binaries.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: uninstall.sh must be run on macOS"
  exit 1
fi

echo "Stopping SkyBridge..."
skybridge stop 2>/dev/null || true

echo "Unloading LaunchDaemon (requires sudo)..."
sudo launchctl bootout system/com.skybridge.daemon 2>/dev/null || true
sudo pfctl -a com.apple/skybridge -F all 2>/dev/null || true
sudo rm -f /Library/LaunchDaemons/com.skybridge.daemon.plist
sudo rm -f /var/run/skybridge.sock
sudo rm -f /usr/local/bin/skybridged /usr/local/bin/skybridge

echo "SkyBridge uninstalled cleanly."
