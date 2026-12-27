# SkyBridge

A lightweight macOS background agent (`skybridged`) + CLI (`skybridge`) + optional native SwiftUI menu bar app that shares your MacBook's in-flight Wi-Fi to your iPhone over a standard USB charging cable—**with zero apps installed on your iPhone**.

## How It Works

1. Your iPhone connects to your MacBook via USB-C/Lightning in Apple's native **CDC-NCM (USB Ethernet)** mode.
2. `skybridged` configures a dedicated private subnet (`10.188.0.1/24`) on the iPhone USB interface and serves:
   - **Embedded DHCPv4** (`10.188.0.2` to the iPhone, gateway + DNS `10.188.0.1`, plus Option 252 WPAD URL in proxy mode).
   - **System-synced DNS forwarder** (`10.188.0.1:53`) reading macOS's live upstream DNS via `scutil --dns` so airline captive portals and airline-only DNS servers work automatically.
   - **Scoped macOS `pf` anchor (`com.apple/skybridge`)** with `scrub in on <usb_if> all min-ttl 65` so forwarded packets leave your MacBook's Wi-Fi (`en0`) with **TTL = 64** (indistinguishable from native macOS traffic).
   - **Optional Stealth Proxy (`10.188.0.1:8888`)** supporting both HTTP/HTTPS `CONNECT` and SOCKS5 plus `http://10.188.0.1:8080/wpad.dat`.
3. Automatically recovers from macOS sleep/wake or cable unplug/replug, and flushes all `pf` rules cleanly on stop.

---

## Quick Start on Your MacBook

### 1. Phase 0 Preflight Check (Read-Only)
Plug in your iPhone (ensure **Personal Hotspot is OFF** on iPhone), then run:
```bash
chmod +x scripts/preflight-check.sh
./scripts/preflight-check.sh
```

### 2. Install the Background Agent & CLI
```bash
./scripts/install.sh
```
This installs `skybridged` and `skybridge` into `/usr/local/bin` and starts the `com.skybridge.daemon` LaunchDaemon.

### 3. In-Flight Workflow
1. Buy / sign in to the airline Wi-Fi on your **MacBook**.
2. Put your **iPhone** in **Airplane Mode** (Wi-Fi OFF, Cellular OFF, Personal Hotspot OFF) and plug it into your MacBook with a data-capable USB cable.
3. Start sharing:
   ```bash
   skybridge start
   skybridge status
   ```
4. Within a few seconds, your iPhone shows **Settings → Ethernet** (`10.188.0.2`) and all apps have internet while charging.

### Common Commands
```bash
skybridge status            # Live state, USB link, DHCP lease, upstream health, traffic
skybridge start             # Start sharing now
skybridge stop              # Stop sharing & cleanly flush pf rules
skybridge toggle            # Flip sharing ON/OFF
skybridge mode nat          # Default: full L3 NAT + TTL=64 (works for all apps/QUIC/iMessage)
skybridge mode proxy        # Stealth: HTTP/HTTPS/SOCKS5 proxy only (100% Mac TCP stack)
skybridge mode both         # Both L3 NAT and HTTP/SOCKS5/WPAD proxy
skybridge auto on           # Auto-start whenever iPhone is plugged in
skybridge doctor            # Diagnose USB, Personal Hotspot conflict, captive portal, DNS
skybridge logs              # Show recent daemon logs
```

### Optional: Native macOS Menu Bar App
On your MacBook (macOS 13+ with Xcode Command Line Tools):
```bash
cd menubar
swift build -c release
.build/release/SkyBridgeMenu &
```

### Verify TTL Normalization at Home (Before Your Flight)
With Airplane Mode ON on your iPhone and `skybridge start` active, browse a site on your iPhone while running on your MacBook:
```bash
sudo tcpdump -i en0 -v -c 20 'tcp[tcpflags] & tcp-syn != 0'
```
Confirm outgoing packets carry `ttl 64`. When done, run `skybridge stop` and confirm clean teardown:
```bash
sudo pfctl -a com.apple/skybridge -sr
```

### Uninstall
```bash
./scripts/uninstall.sh
```
