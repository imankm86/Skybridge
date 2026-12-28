#!/usr/bin/env bash
# Builds a self-contained, double-clickable macOS menu bar app: dist/SkyBridge.app
# Run on macOS (macOS 13+ with Xcode Command Line Tools). Go is NOT required—
# prebuilt macOS binaries are downloaded automatically from GitHub Releases if missing.
# Pass --install to copy directly into /Applications/SkyBridge.app and launch it.
set -euo pipefail

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: build-app.sh must be run on macOS"
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
ARCH="$(uname -m)"
GOARCH="amd64"
[[ "${ARCH}" == "arm64" ]] && GOARCH="arm64"

APP_DIR="${ROOT_DIR}/dist/SkyBridge.app"
PREBUILT_DIR="${ROOT_DIR}/dist/darwin-${GOARCH}"
PREBUILT_TAR="${ROOT_DIR}/prebuilt/skybridge-darwin-${GOARCH}.tar.gz"

if command -v go >/dev/null 2>&1; then
  echo "Building Go binaries locally for darwin/${GOARCH}..."
  (cd "${ROOT_DIR}" && make "build-darwin-${GOARCH}")
elif [[ -f "${PREBUILT_TAR}" && ( ! -x "${PREBUILT_DIR}/skybridged" || ! -x "${PREBUILT_DIR}/skybridge" || "${PREBUILT_TAR}" -nt "${PREBUILT_DIR}/skybridged" || "${PREBUILT_TAR}" -nt "${PREBUILT_DIR}/skybridge" ) ]]; then
  mkdir -p "${PREBUILT_DIR}"
  echo "Unpacking prebuilt macOS (${GOARCH}) binaries from ${PREBUILT_TAR}..."
  tar -xzf "${PREBUILT_TAR}" -C "${PREBUILT_DIR}"
  chmod +x "${PREBUILT_DIR}/skybridge" "${PREBUILT_DIR}/skybridged"
elif [[ ! -x "${PREBUILT_DIR}/skybridged" || ! -x "${PREBUILT_DIR}/skybridge" ]]; then
  echo "error: prebuilt binaries not found at ${PREBUILT_TAR} and Go is not installed."
  exit 1
fi

if ! command -v swift >/dev/null 2>&1; then
  echo "error: Swift toolchain not found (needed only for the native menu bar app)."
  echo "       Either install Xcode Command Line Tools: xcode-select --install"
  echo "       Or run the built-in browser UI right now without Xcode:"
  echo "         ./scripts/install.sh && skybridge ui"
  exit 1
fi

echo "Building native SwiftUI menu bar app..."
(cd "${ROOT_DIR}/menubar" && swift build -c release)
SWIFT_BIN="$(cd "${ROOT_DIR}/menubar" && swift build -c release --show-bin-path)/SkyBridgeMenu"

echo "Packaging ${APP_DIR}..."
rm -rf "${APP_DIR}"
mkdir -p "${APP_DIR}/Contents/MacOS" "${APP_DIR}/Contents/Resources"

cp "${SWIFT_BIN}" "${APP_DIR}/Contents/MacOS/SkyBridge"
chmod +x "${APP_DIR}/Contents/MacOS/SkyBridge"

cp "${PREBUILT_DIR}/skybridge" "${APP_DIR}/Contents/Resources/skybridge"
cp "${PREBUILT_DIR}/skybridged" "${APP_DIR}/Contents/Resources/skybridged"
cp "${ROOT_DIR}/launchd/com.skybridge.daemon.plist" "${APP_DIR}/Contents/Resources/com.skybridge.daemon.plist"
if [[ -f "${ROOT_DIR}/assets/AppIcon.icns" ]]; then
  cp "${ROOT_DIR}/assets/AppIcon.icns" "${APP_DIR}/Contents/Resources/AppIcon.icns"
fi
chmod +x "${APP_DIR}/Contents/Resources/skybridge" "${APP_DIR}/Contents/Resources/skybridged"

# Bundle a self-contained helper installer invoked by the in-app "Install Background Agent" button.
cat > "${APP_DIR}/Contents/Resources/install.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
RES_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
mkdir -p /usr/local/bin /Library/LaunchDaemons
install -m 0755 "${RES_DIR}/skybridged" /usr/local/bin/skybridged
install -m 0755 "${RES_DIR}/skybridge" /usr/local/bin/skybridge
install -m 0644 "${RES_DIR}/com.skybridge.daemon.plist" /Library/LaunchDaemons/com.skybridge.daemon.plist
launchctl bootout system/com.skybridge.daemon 2>/dev/null || true
launchctl bootstrap system /Library/LaunchDaemons/com.skybridge.daemon.plist
EOF
chmod +x "${APP_DIR}/Contents/Resources/install.sh"

cat > "${APP_DIR}/Contents/Info.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleDevelopmentRegion</key>
    <string>en</string>
    <key>CFBundleExecutable</key>
    <string>SkyBridge</string>
    <key>CFBundleIconFile</key>
    <string>AppIcon</string>
    <key>CFBundleIdentifier</key>
    <string>com.skybridge.menu</string>
    <key>CFBundleInfoDictionaryVersion</key>
    <string>6.0</string>
    <key>CFBundleName</key>
    <string>SkyBridge</string>
    <key>CFBundleDisplayName</key>
    <string>SkyBridge</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleShortVersionString</key>
    <string>0.1.0</string>
    <key>CFBundleVersion</key>
    <string>1</string>
    <key>LSMinimumSystemVersion</key>
    <string>13.0</string>
    <key>LSUIElement</key>
    <true/>
    <key>NSHighResolutionCapable</key>
    <true/>
</dict>
</plist>
EOF

echo "Built ${APP_DIR}"

if [[ "${1:-}" == "--install" ]]; then
  echo "Installing to /Applications/SkyBridge.app..."
  pkill -x SkyBridge 2>/dev/null || true
  sleep 0.3
  rm -rf /Applications/SkyBridge.app
  cp -R "${APP_DIR}" /Applications/SkyBridge.app
  open /Applications/SkyBridge.app
  echo "Launched SkyBridge in your menu bar!"
else
  echo "Run 'open ${APP_DIR}' (or './scripts/build-app.sh --install' to copy to /Applications)."
fi
