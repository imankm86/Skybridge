#!/usr/bin/env bash
# Phase 0 read-only diagnostic script for SkyBridge on macOS.
# Run this on your MacBook with your iPhone plugged in via USB (Personal Hotspot OFF).
set -euo pipefail

echo "============================================================"
echo " SkyBridge Preflight Check (macOS -> iPhone USB Sharing)"
echo "============================================================"

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "[FAIL] This script is intended to run on macOS (detected: $(uname -s))."
  exit 1
fi

echo
echo "1. macOS & Hardware Info"
sw_vers
echo "Architecture: $(uname -m)"

echo
echo "2. Upstream Internet Interface"
UPSTREAM_IF=$(route -n get default 2>/dev/null | awk '/interface:/{print $2; exit}' || true)
if [[ -n "${UPSTREAM_IF}" ]]; then
  UPSTREAM_IP=$(ipconfig getifaddr "${UPSTREAM_IF}" 2>/dev/null || true)
  echo "[OK] Default route interface: ${UPSTREAM_IF} (IP: ${UPSTREAM_IP:-none})"
else
  echo "[WARN] No default route found. Connect your MacBook to Wi-Fi first."
fi

echo
echo "3. Checking for Connected iPhone USB / CDC-NCM Interface"
HW_PORTS=$(networksetup -listallhardwareports 2>/dev/null || true)
IPHONE_IF=$(echo "${HW_PORTS}" | awk '
  /Hardware Port: iPhone USB/ { found=1; next }
  found && /Device:/ { print $2; exit }
')

if [[ -n "${IPHONE_IF}" ]]; then
  echo "[OK] Found macOS 'iPhone USB' hardware port on device: ${IPHONE_IF}"
  ifconfig "${IPHONE_IF}" 2>/dev/null | sed 's/^/     /'
  IPHONE_IP=$(ipconfig getifaddr "${IPHONE_IF}" 2>/dev/null || true)
  if [[ "${IPHONE_IP}" == 172.20.10.* ]]; then
    echo "[WARN] ${IPHONE_IF} has IP ${IPHONE_IP} — iPhone Personal Hotspot appears to be ON!"
    echo "       Turn OFF Settings -> Personal Hotspot on your iPhone for reverse tethering."
  fi
else
  echo "[INFO] 'iPhone USB' interface not currently enumerated."
  echo "       Checking USB bus for connected Apple mobile devices..."
  if ioreg -p IOUSB -w0 -l 2>/dev/null | grep -qiE "iPhone|iPad"; then
    echo "[OK] iPhone detected on USB bus (currently in Mode 1 / usbmux-only)."
    echo "     Note: macOS switches iPhone to Mode 3 (CDC-NCM) when Tethered Caching"
    echo "     or Internet Sharing is active, or when skybridged triggers tethered mode."
  else
    echo "[WARN] No iPhone detected on USB bus. Check your cable (must support data, not charge-only)"
    echo "       and unlock your iPhone / tap 'Trust This Computer'."
  fi
fi

echo
echo "4. Checking Apple Content Caching / Tethered Mode CLI"
if command -v AssetCacheManagerUtil >/dev/null 2>&1; then
  echo "[OK] AssetCacheManagerUtil is available at $(command -v AssetCacheManagerUtil)"
  AssetCacheManagerUtil status 2>/dev/null | head -n 10 | sed 's/^/     /' || true
else
  echo "[INFO] AssetCacheManagerUtil not found."
fi

echo
echo "5. Checking macOS pf Firewall Anchor Compatibility"
if [[ -f /etc/pf.conf ]]; then
  if grep -q 'nat-anchor "com.apple/\*"' /etc/pf.conf && grep -q 'scrub-anchor "com.apple/\*"' /etc/pf.conf; then
    echo "[OK] /etc/pf.conf includes com.apple/* scrub and nat wildcard anchors."
  else
    echo "[WARN] /etc/pf.conf does not appear to have stock com.apple/* wildcard anchors."
  fi
else
  echo "[WARN] /etc/pf.conf not found."
fi

if command -v pfctl >/dev/null 2>&1; then
  echo "[OK] pfctl found at $(command -v pfctl)"
else
  echo "[FAIL] pfctl not found."
fi

echo
echo "6. Checking Upstream DNS Resolvers (scutil --dns)"
scutil --dns 2>/dev/null | awk '/nameserver\[[0-9]+\]/{print "     " $0}' | head -n 8 || true

echo
echo "7. Checking Internet / Captive Portal Probe"
BODY=$(curl -fsS --max-time 4 http://captive.apple.com/hotspot-detect.html 2>/dev/null || true)
if echo "${BODY}" | grep -q "Success"; then
  echo "[OK] Upstream internet reachable (no active captive portal block)."
else
  echo "[WARN] Captive portal probe did not return Apple Success (offline or behind login portal)."
fi

echo
echo "============================================================"
echo " Preflight Check Complete"
echo "============================================================"
