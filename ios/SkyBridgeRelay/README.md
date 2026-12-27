# SkyBridge Relay (iOS Companion App)

Lightweight, zero-dependency SwiftUI iOS app for sharing your **iPhone's Wi-Fi** (e.g., phone-only airline Wi-Fi pass or free T-Mobile in-flight Wi-Fi) to your **MacBook over a standard USB cable** — even with Airplane Mode ON and Cellular OFF.

## Install on Your iPhone (Xcode)
1. Open the generated Xcode project:
   ```bash
   open ios/SkyBridgeRelay/SkyBridgeRelay.xcodeproj
   ```
   *(If the `.xcodeproj` ever needs regenerating, run `cd ios/SkyBridgeRelay && xcodegen generate`.)*
2. Select the **SkyBridgeRelay** target → **Signing & Capabilities** → pick your **Apple Developer Team** (and change Bundle Identifier if desired, e.g. `com.<yourname>.skybridgerelay`).
3. Plug in your iPhone, pick it as the run destination at the top of Xcode, and press **⌘R** (Run).

## Usage
1. Connect your iPhone to Wi-Fi (Airplane Mode ON + Wi-Fi ON works great).
2. Open **SkyBridge Relay** on your iPhone and flip the switch **ON** (port `8888`).
3. On your MacBook, open **SkyBridge** in the menu bar, switch direction to **iPhone → Mac**, and flip sharing **ON**.
   - SkyBridge tunnels directly over macOS's built-in `/var/run/usbmuxd` USB daemon (300+ Mbps, zero third-party Mac tools) and automatically sets/restores your MacBook's System Proxy.
