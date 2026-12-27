# SkyBridge

A tiny macOS menu bar app (`SkyBridge.app`) + background agent (`skybridged`) + CLI (`skybridge`) that shares your MacBook's in-flight Wi-Fi to your iPhone over a standard USB charging cable—**with zero apps installed on your iPhone**.

## Features

- **Tiny Menu Bar Popover UI (`SkyBridge.app`)**:
  - One-click **Share Flight Wi-Fi** toggle switch
  - Live **iPhone USB connectivity indicator** + **Check USB** button (detects cable, CDC-NCM Ethernet interface, Personal Hotspot conflicts, and DHCP lease)
  - Live **Upstream Wi-Fi & Captive Portal** status (with one-click portal login shortcut)
  - **Routing Mode** picker (`NAT + TTL=64`, `Stealth Proxy`, `Both`)
  - Live session traffic counters & expandable **Flight & USB Diagnostics**
  - Built-in one-click **Install Background Agent** button
- **Zero-Xcode Web Control Panel (`skybridge ui`)**: Embedded directly inside the `skybridge` binary (`http://127.0.0.1:18800`) if you prefer a browser control card without compiling Swift.
- **Airline Wi-Fi Resilient Background Agent (`skybridged`)**:
  - Embedded RFC 2131 DHCPv4 server (`10.188.0.1` → `10.188.0.2`) bound to the iPhone USB interface
  - System-synced DNS forwarder (`scutil --dns`) so airline captive portals work cleanly
  - Scoped macOS `pf` anchor (`com.apple/skybridge`) with `min-ttl 65` ingress scrub so forwarded packets leave Wi-Fi with **TTL = 64**
  - Optional dual HTTP/HTTPS `CONNECT` + SOCKS5 proxy (`10.188.0.1:8888`) and WPAD PAC server (`:8080/wpad.dat`)
  - Automatic sleep/wake & unplug/replug recovery and clean `pf` teardown on stop

---

## Quick Start on Your MacBook

### Option A: Tiny Native Menu Bar App (`SkyBridge.app` — Recommended)
On your MacBook (macOS 13+ with Xcode Command Line Tools & Go):
```bash
./scripts/build-app.sh --install
```
This builds `SkyBridge.app`, copies it to `/Applications/SkyBridge.app`, and launches it in your menu bar:
1. Click the **airplane icon** in the top-right menu bar.
2. Click **Install Background Agent** once (enters your Mac admin password/Touch ID to load `skybridged`).
3. Plug in your iPhone (Airplane Mode ON, Personal Hotspot OFF), click **Check USB** to verify the cable, and flip **Share Flight Wi-Fi** ON.

### Option B: CLI + Built-In Local Web UI (No Swift/Xcode Required)
```bash
./scripts/install.sh
skybridge ui
```
Opens a compact control panel in your browser at `http://127.0.0.1:18800` with the same toggle switch, **Check USB** button, mode buttons, and live diagnostics.

### Phase 0 Read-Only Preflight Check
```bash
./scripts/preflight-check.sh
```

---

## CLI Reference
```bash
skybridge ui                  # Open compact local control UI (http://127.0.0.1:18800)
skybridge status              # Live state, USB link, DHCP lease, upstream Wi-Fi, traffic
skybridge check-usb           # Immediate live check of iPhone USB cable & Wi-Fi readiness
skybridge start               # Enable sharing now
skybridge stop                # Disable sharing & cleanly flush pf rules
skybridge toggle              # Flip sharing ON/OFF
skybridge mode nat|proxy|both # Switch routing mode
skybridge auto on|off         # Auto-start whenever iPhone is plugged in
skybridge doctor              # Run full diagnostics checklist
skybridge logs                # Show recent daemon logs
```

### Verify TTL Normalization at Home (Before Your Flight)
With Airplane Mode ON on your iPhone and sharing enabled, browse a page on your iPhone while running on your MacBook:
```bash
sudo tcpdump -i en0 -v -c 20 'tcp[tcpflags] & tcp-syn != 0'
```
Confirm outgoing packets carry `ttl 64`. When done, toggle sharing OFF and verify clean teardown:
```bash
sudo pfctl -a com.apple/skybridge -sr
```

### Uninstall
```bash
./scripts/uninstall.sh
rm -rf /Applications/SkyBridge.app
```
