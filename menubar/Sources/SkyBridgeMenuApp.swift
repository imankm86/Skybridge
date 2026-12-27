import AppKit
import SwiftUI

@main
struct SkyBridgeMenuApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate

    var body: some Scene {
        Settings {
            EmptyView()
        }
    }
}

// MARK: - Control Center Surface Helpers

private struct ControlCenterCard<Content: View>: View {
    var tint: Color? = nil
    var padding: CGFloat = 12
    @ViewBuilder let content: Content

    var body: some View {
        content
            .padding(padding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(
                ZStack {
                    RoundedRectangle(cornerRadius: 14, style: .continuous)
                        .fill(.regularMaterial)
                    if let tint {
                        RoundedRectangle(cornerRadius: 14, style: .continuous)
                            .fill(tint.opacity(0.11))
                    }
                }
            )
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .strokeBorder(
                        (tint ?? Color.primary).opacity(tint == nil ? 0.08 : 0.25),
                        lineWidth: 0.75
                    )
            )
            .shadow(color: Color.black.opacity(0.06), radius: 4, x: 0, y: 1.5)
    }
}

private struct CircleBadgeIcon: View {
    let systemName: String
    let active: Bool
    var activeGradient: [Color] = [Color.accentColor, Color.blue]
    var inactiveColor: Color = Color.primary.opacity(0.10)
    var size: CGFloat = 34
    var iconSize: CGFloat = 15

    var body: some View {
        ZStack {
            if active {
                Circle()
                    .fill(
                        LinearGradient(
                            colors: activeGradient,
                            startPoint: .topLeading,
                            endPoint: .bottomTrailing
                        )
                    )
                    .shadow(color: activeGradient.first?.opacity(0.35) ?? .clear, radius: 6, x: 0, y: 2)
            } else {
                Circle()
                    .fill(inactiveColor)
            }
            Image(systemName: systemName)
                .font(.system(size: iconSize, weight: .semibold))
                .foregroundColor(active ? .white : .secondary)
        }
        .frame(width: size, height: size)
    }
}

private struct InteractiveTileStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        InteractiveTileBody(configuration: configuration)
    }
}

private struct InteractiveTileBody: View {
    let configuration: ButtonStyle.Configuration
    @State private var hovering = false

    var body: some View {
        configuration.label
            .scaleEffect(configuration.isPressed ? 0.975 : 1.0)
            .brightness(hovering && !configuration.isPressed ? 0.03 : 0.0)
            .animation(.easeOut(duration: 0.14), value: configuration.isPressed)
            .animation(.easeOut(duration: 0.14), value: hovering)
            .onHover { hovering = $0 }
    }
}

// MARK: - Main Popover View

struct PopoverContentView: View {
    @ObservedObject var store: BridgeStore
    @State private var showDiagnostics = false
    @State private var showModePicker = false

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if store.daemonOffline {
                setupBannerCard
            }

            heroPowerCard
            visualBridgeCard
            controlTileRow

            if showModePicker && !store.daemonOffline {
                modeDrawerCard
                    .transition(.opacity.combined(with: .move(edge: .top)))
            }

            if let st = store.status, st.state == "active" || st.session_bytes_in > 0 || st.session_bytes_out > 0 {
                telemetryCard(st)
                    .transition(.opacity.combined(with: .move(edge: .top)))
            }

            if showDiagnostics {
                diagnosticsCard
                    .transition(.opacity.combined(with: .move(edge: .top)))
            }

            if let notice = store.actionNotice {
                HStack(spacing: 6) {
                    Image(systemName: "info.circle.fill")
                        .font(.caption)
                        .foregroundColor(.accentColor)
                    Text(notice)
                        .font(.caption)
                        .foregroundColor(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .padding(.horizontal, 4)
            }

            footerBar
        }
        .padding(12)
        .frame(width: 332)
        .background(.ultraThinMaterial)
    }

    // MARK: - Setup Banner (when daemon not yet installed)

    private var setupBannerCard: some View {
        ControlCenterCard(tint: .orange, padding: 11) {
            VStack(alignment: .leading, spacing: 8) {
                HStack(spacing: 8) {
                    CircleBadgeIcon(
                        systemName: "wrench.and.screwdriver.fill",
                        active: true,
                        activeGradient: [.orange, .yellow],
                        size: 30,
                        iconSize: 13
                    )
                    VStack(alignment: .leading, spacing: 1) {
                        Text("Finish One-Time Setup")
                            .font(.system(size: 12.5, weight: .semibold))
                        Text("Install the background agent to share Wi-Fi over USB.")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                }
                Button(action: { store.installBackgroundHelper() }) {
                    HStack {
                        Spacer()
                        if store.isInstalling {
                            ProgressView()
                                .controlSize(.small)
                                .scaleEffect(0.8)
                        }
                        Text(store.isInstalling ? "Installing Helper…" : "Install Background Agent")
                            .font(.system(size: 12, weight: .semibold))
                        Spacer()
                    }
                    .padding(.vertical, 5)
                }
                .buttonStyle(.borderedProminent)
                .tint(.orange)
                .disabled(store.isInstalling)
            }
        }
    }

    // MARK: - Hero Control Center Power Module

    private var heroPowerCard: some View {
        let isOn = Binding<Bool>(
            get: { store.status?.enabled ?? false },
            set: { store.setSharing($0) }
        )
        let active = store.isSharingActive
        let hasError = store.hasUSBConflict || store.status?.state == "error"

        return ControlCenterCard(
            tint: hasError ? .red : (active ? .green : nil),
            padding: 12
        ) {
            HStack(spacing: 11) {
                CircleBadgeIcon(
                    systemName: hasError ? "exclamationmark.triangle.fill" : "airplane",
                    active: active || hasError,
                    activeGradient: hasError
                        ? [.red, .orange]
                        : [Color(red: 0.16, green: 0.78, blue: 0.45), Color(red: 0.08, green: 0.58, blue: 0.96)],
                    size: 38,
                    iconSize: 17
                )

                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 6) {
                        Text("SkyBridge")
                            .font(.system(size: 14, weight: .semibold))
                        statusPill
                    }
                    heroSubtitleView
                }

                Spacer(minLength: 4)

                Toggle("", isOn: isOn)
                    .labelsHidden()
                    .toggleStyle(.switch)
                    .tint(.green)
                    .disabled(store.daemonOffline || store.isToggling)
            }
        }
    }

    @ViewBuilder
    private var heroSubtitleView: some View {
        if store.daemonOffline {
            Text("Agent offline · USB check active")
                .font(.system(size: 11))
                .foregroundColor(.secondary)
        } else if let st = store.status, st.state == "active" {
            let badge = store.isPhoneToMac
                ? (store.isSysProxyActive ? "USB Proxy" : "Relay")
                : (st.pf_active ? "TTL 64" : "Native")
            if let started = st.startedDate {
                TimelineView(.periodic(from: .now, by: 1.0)) { context in
                    let dur = Formatters.elapsed(since: started, now: context.date)
                    Text("Live \(dur) · \(badge)")
                        .font(.system(size: 11).monospacedDigit())
                        .foregroundColor(.secondary)
                }
            } else {
                Text("Sharing over USB · \(badge)")
                    .font(.system(size: 11))
                    .foregroundColor(.secondary)
            }
        } else if store.status?.state == "waiting_phone_proxy" {
            Text("Open SkyBridge Relay on iPhone (:\(store.phoneProxyPort))")
                .font(.system(size: 11))
                .foregroundColor(.orange)
                .lineLimit(2)
        } else if let err = store.status?.last_error, !err.isEmpty {
            Text(err)
                .font(.system(size: 11))
                .foregroundColor(.red)
                .lineLimit(2)
        } else if store.status?.enabled == true {
            Text("Waiting for iPhone USB cable…")
                .font(.system(size: 11))
                .foregroundColor(.orange)
        } else if store.isPhoneToMac {
            let ready = store.isPhoneProxyReachable ? "iPhone Relay ready" : "iPhone Wi-Fi → MacBook USB"
            Text(ready)
                .font(.system(size: 11))
                .foregroundColor(.secondary)
        } else {
            let count = store.connectedDeviceCount
            Text(count > 0 ? "Ready · \(count == 1 ? "1 device" : "\(count) devices") on USB" : "Flight Wi-Fi → iPhone USB")
                .font(.system(size: 11))
                .foregroundColor(.secondary)
        }
    }

    private var statusPill: some View {
        let (label, color): (String, Color) = {
            if store.daemonOffline { return ("SETUP", .orange) }
            guard let st = store.status else { return ("…", .secondary) }
            switch st.state {
            case "active": return ("LIVE", .green)
            case "conflict", "error": return (st.state.uppercased(), .red)
            case "waiting_usb", "waiting_phone_proxy", "activating_usb", "attaching", "recovering": return ("WAIT", .orange)
            default: return ("OFF", .secondary)
            }
        }()

        return HStack(spacing: 4) {
            if label == "LIVE" {
                Circle()
                    .fill(Color.green)
                    .frame(width: 5, height: 5)
            }
            Text(label)
                .font(.system(size: 9.5, weight: .bold))
                .tracking(0.4)
        }
        .padding(.horizontal, 6.5)
        .padding(.vertical, 2)
        .background(color.opacity(0.16))
        .foregroundColor(color)
        .clipShape(Capsule())
    }

    // MARK: - Live Visual Bridge Card (Wi-Fi -> MacBook -> iPhone(s))

    private var visualBridgeCard: some View {
        let wifiUp = store.status?.upstream.online == true
        let wifiPortal = store.status?.upstream.captive_portal == true
        let usbReady = store.hasUSBConnected && !store.hasUSBConflict
        let sharing = store.isSharingActive
        let pfShield = store.status?.pf_active == true

        return ControlCenterCard(padding: 12) {
            VStack(alignment: .leading, spacing: 11) {
                // Card header + Check USB button
                HStack {
                    Text("CONNECTION BRIDGE")
                        .font(.system(size: 10, weight: .semibold))
                        .tracking(0.6)
                        .foregroundColor(.secondary)
                    Spacer()
                    Button(action: { store.checkUSBNow() }) {
                        HStack(spacing: 4) {
                            Image(systemName: "arrow.clockwise")
                                .font(.system(size: 10, weight: .semibold))
                                .rotationEffect(.degrees(store.isCheckingUSB ? 360 : 0))
                                .animation(
                                    store.isCheckingUSB
                                        ? .linear(duration: 0.8).repeatForever(autoreverses: false)
                                        : .default,
                                    value: store.isCheckingUSB
                                )
                            Text(store.isCheckingUSB ? "Checking" : "Check USB")
                                .font(.system(size: 10.5, weight: .semibold))
                        }
                        .padding(.horizontal, 8)
                        .padding(.vertical, 3.5)
                        .background(Color.primary.opacity(0.07))
                        .clipShape(Capsule())
                    }
                    .buttonStyle(InteractiveTileStyle())
                    .disabled(store.isCheckingUSB)
                }

                // Direction switcher pill: Mac -> iPhone | iPhone -> Mac
                if !store.daemonOffline {
                    HStack(spacing: 3) {
                        directionChip(
                            title: "Mac → iPhone",
                            selected: !store.isPhoneToMac,
                            action: { store.setDirection("mac-to-phone") }
                        )
                        directionChip(
                            title: "iPhone → Mac",
                            selected: store.isPhoneToMac,
                            action: { store.setDirection("phone-to-mac") }
                        )
                    }
                    .padding(2.5)
                    .background(Color.primary.opacity(0.06))
                    .clipShape(Capsule())
                }

                // 3-node visual bridge flow (reverses cleanly for iPhone -> Mac)
                if store.isPhoneToMac {
                    HStack(spacing: 0) {
                        bridgeNode(
                            icon: "iphone",
                            title: "iPhone",
                            subtitle: store.isPhoneProxyReachable ? "Wi-Fi OK" : (store.hasUSBConnected ? "Open App" : "Unplugged"),
                            active: store.hasUSBConnected,
                            gradient: store.isPhoneProxyReachable ? [.green, .teal] : [.orange, .yellow],
                            badgeIcon: store.isPhoneProxyReachable ? "wifi" : nil,
                            badgeColor: .green
                        )

                        BridgeConnector(active: sharing && store.isPhoneProxyReachable, color: .green)

                        bridgeNode(
                            icon: "cable.connector",
                            title: "USB Cable",
                            subtitle: "Port \(store.phoneProxyPort)",
                            active: sharing,
                            gradient: [.indigo, .blue],
                            badgeIcon: nil,
                            badgeColor: .clear
                        )

                        BridgeConnector(active: sharing && store.isSysProxyActive, color: .blue)

                        bridgeNode(
                            icon: "laptopcomputer",
                            title: "MacBook",
                            subtitle: store.isSysProxyActive ? "Online" : "Ready",
                            active: sharing && store.isSysProxyActive,
                            gradient: [.blue, .cyan],
                            badgeIcon: store.isSysProxyActive ? "checkmark.circle.fill" : nil,
                            badgeColor: .green
                        )
                    }
                    .padding(.vertical, 2)
                } else {
                    HStack(spacing: 0) {
                        bridgeNode(
                            icon: wifiPortal ? "wifi.exclamationmark" : "wifi",
                            title: store.status?.upstream.interface.isEmpty == false ? (store.status?.upstream.interface ?? "Wi-Fi") : "Wi-Fi",
                            subtitle: wifiPortal ? "Portal" : (wifiUp ? "Online" : "Offline"),
                            active: wifiUp || wifiPortal,
                            gradient: wifiPortal ? [.orange, .yellow] : [.blue, .cyan],
                            badgeIcon: nil,
                            badgeColor: .clear
                        )
                        .onTapGesture {
                            if wifiPortal { store.openCaptivePortal() }
                        }

                        BridgeConnector(active: sharing && wifiUp, color: .blue)

                        bridgeNode(
                            icon: "laptopcomputer",
                            title: "MacBook",
                            subtitle: pfShield ? "TTL 64" : (sharing ? "Bridge" : "Host"),
                            active: sharing,
                            gradient: [.indigo, .blue],
                            badgeIcon: pfShield ? "checkmark.shield.fill" : nil,
                            badgeColor: .green
                        )

                        BridgeConnector(active: sharing && usbReady, color: .green)

                        bridgeNode(
                            icon: store.connectedDeviceCount > 1 ? "iphone.gen3" : "iphone",
                            title: store.connectedDeviceCount > 1 ? "\(store.connectedDeviceCount) Devices" : "iPhone",
                            subtitle: store.hasUSBConflict ? "Conflict" : (usbReady ? (sharing ? "Online" : "USB OK") : "Unplugged"),
                            active: usbReady || store.hasUSBConflict,
                            gradient: store.hasUSBConflict
                                ? [.red, .orange]
                                : (sharing ? [.green, Color(red: 0.12, green: 0.72, blue: 0.52)] : [.teal, .blue]),
                            badgeIcon: store.connectedDeviceCount > 1 ? "\(min(store.connectedDeviceCount, 9)).circle.fill" : nil,
                            badgeColor: .blue
                        )
                    }
                    .padding(.vertical, 2)
                }

                // Detail bar: phone->mac relay hint / captive portal / hotspot conflict / connected device chips
                if store.isPhoneToMac {
                    if store.status?.state == "waiting_phone_proxy" {
                        HStack(spacing: 7) {
                            Image(systemName: "iphone.radiowaves.left.and.right")
                                .foregroundColor(.orange)
                                .font(.system(size: 12))
                            Text("Open SkyBridge Relay on your iPhone and tap Start (port \(store.phoneProxyPort)).")
                                .font(.system(size: 11, weight: .medium))
                                .foregroundColor(.orange)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .padding(.horizontal, 9)
                        .padding(.vertical, 6)
                        .background(Color.orange.opacity(0.12))
                        .cornerRadius(9)
                    } else if store.hasUSBConnected {
                        HStack(spacing: 6) {
                            HStack(spacing: 5) {
                                Circle()
                                    .fill(sharing ? Color.green : (store.isPhoneProxyReachable ? Color.teal : Color.orange))
                                    .frame(width: 6, height: 6)
                                Text(sharing ? "System Proxy Active" : (store.isPhoneProxyReachable ? "iPhone Relay Ready" : "USB Connected"))
                                    .font(.system(size: 11, weight: .medium))
                            }
                            .padding(.horizontal, 8)
                            .padding(.vertical, 4)
                            .background(Color.primary.opacity(0.06))
                            .clipShape(Capsule())

                            Spacer(minLength: 4)

                            Button(store.copiedProxy ? "Copied" : store.localRelayAddr) {
                                store.copyToClipboard("export ALL_PROXY=http://\(store.localRelayAddr)")
                            }
                            .buttonStyle(.plain)
                            .font(.system(size: 10.5, design: .monospaced))
                            .foregroundColor(.secondary)
                            .padding(.horizontal, 7)
                            .padding(.vertical, 4)
                            .background(Color.primary.opacity(0.04))
                            .clipShape(Capsule())
                        }
                    } else {
                        HStack(spacing: 6) {
                            Image(systemName: "cable.connector")
                                .font(.system(size: 11))
                                .foregroundColor(.secondary)
                            Text("Connect your iPhone with a USB cable and open SkyBridge Relay.")
                                .font(.system(size: 11))
                                .foregroundColor(.secondary)
                        }
                    }
                } else if wifiPortal {
                    HStack(spacing: 8) {
                        Image(systemName: "safari.fill")
                            .foregroundColor(.orange)
                            .font(.system(size: 13))
                        Text("Airline Wi-Fi sign-in required")
                            .font(.system(size: 11.5, weight: .medium))
                        Spacer()
                        Button("Open Portal") { store.openCaptivePortal() }
                            .buttonStyle(.borderedProminent)
                            .tint(.orange)
                            .controlSize(.mini)
                    }
                    .padding(.horizontal, 9)
                    .padding(.vertical, 6)
                    .background(Color.orange.opacity(0.12))
                    .cornerRadius(9)
                } else if store.hasUSBConflict {
                    HStack(spacing: 7) {
                        Image(systemName: "personalhotspot")
                            .foregroundColor(.red)
                            .font(.system(size: 12))
                        Text("Turn OFF Personal Hotspot on iPhone to share over USB.")
                            .font(.system(size: 11, weight: .medium))
                            .foregroundColor(.red)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(.horizontal, 9)
                    .padding(.vertical, 6)
                    .background(Color.red.opacity(0.12))
                    .cornerRadius(9)
                } else if !store.connectedDeviceLabels.isEmpty {
                    ScrollView(.horizontal, showsIndicators: false) {
                        HStack(spacing: 6) {
                            ForEach(Array(store.connectedDeviceLabels.enumerated()), id: \.offset) { _, label in
                                HStack(spacing: 5) {
                                    Circle()
                                        .fill(sharing ? Color.green : Color.teal)
                                        .frame(width: 6, height: 6)
                                    Text(label)
                                        .font(.system(size: 11, weight: .medium))
                                        .lineLimit(1)
                                }
                                .padding(.horizontal, 8)
                                .padding(.vertical, 4)
                                .background(Color.primary.opacity(0.06))
                                .clipShape(Capsule())
                            }
                            if let ip = store.status?.upstream.ipv4, !ip.isEmpty {
                                HStack(spacing: 4) {
                                    Image(systemName: "wifi")
                                        .font(.system(size: 9))
                                        .foregroundColor(.secondary)
                                    Text(ip)
                                        .font(.system(size: 10.5).monospacedDigit())
                                        .foregroundColor(.secondary)
                                }
                                .padding(.horizontal, 7)
                                .padding(.vertical, 4)
                                .background(Color.primary.opacity(0.04))
                                .clipShape(Capsule())
                            }
                        }
                    }
                } else {
                    HStack(spacing: 6) {
                        Image(systemName: "cable.connector")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                        Text("Connect your iPhone with a data-capable USB cable.")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                }
            }
        }
    }

    private func directionChip(title: String, selected: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title)
                .font(.system(size: 10.5, weight: selected ? .semibold : .medium))
                .foregroundColor(selected ? .primary : .secondary)
                .frame(maxWidth: .infinity)
                .padding(.vertical, 4)
                .background(selected ? Color.primary.opacity(0.13) : Color.clear)
                .clipShape(Capsule())
        }
        .buttonStyle(.plain)
    }

    private func bridgeNode(
        icon: String,
        title: String,
        subtitle: String,
        active: Bool,
        gradient: [Color],
        badgeIcon: String?,
        badgeColor: Color
    ) -> some View {
        VStack(spacing: 4) {
            ZStack(alignment: .bottomTrailing) {
                CircleBadgeIcon(
                    systemName: icon,
                    active: active,
                    activeGradient: gradient,
                    size: 36,
                    iconSize: 15
                )
                if let badgeIcon {
                    Image(systemName: badgeIcon)
                        .font(.system(size: 12))
                        .foregroundStyle(.white, badgeColor)
                        .background(Circle().fill(Color(NSColor.windowBackgroundColor)).padding(1))
                        .offset(x: 3, y: 2)
                }
            }
            Text(title)
                .font(.system(size: 11, weight: .semibold))
                .lineLimit(1)
            Text(subtitle)
                .font(.system(size: 9.5))
                .foregroundColor(.secondary)
                .lineLimit(1)
        }
        .frame(width: 72)
    }

    // MARK: - 2-Column Control Center Utility Tiles

    private var controlTileRow: some View {
        let mode = store.status?.mode ?? "nat"
        let autoOn = store.status?.auto_start ?? false

        return HStack(spacing: 10) {
            // Left Tile: Routing Mode (Mac -> iPhone) OR iPhone Port (iPhone -> Mac)
            Button(action: {
                withAnimation(.spring(response: 0.28, dampingFraction: 0.85)) {
                    showModePicker.toggle()
                }
            }) {
                ControlCenterCard(tint: showModePicker ? .blue : nil, padding: 10) {
                    HStack(spacing: 9) {
                        CircleBadgeIcon(
                            systemName: store.isPhoneToMac ? "antenna.radiowaves.left.and.right" : modeIcon(mode),
                            active: true,
                            activeGradient: store.isPhoneToMac ? [.green, .teal] : (mode == "proxy" ? [.purple, .indigo] : [.blue, .cyan]),
                            size: 30,
                            iconSize: 13
                        )
                        VStack(alignment: .leading, spacing: 1) {
                            Text(store.isPhoneToMac ? "Relay Port" : "Mode")
                                .font(.system(size: 12, weight: .semibold))
                                .foregroundColor(.primary)
                            Text(store.isPhoneToMac ? "iPhone :\(store.phoneProxyPort)" : modeLabel(mode))
                                .font(.system(size: 10.5))
                                .foregroundColor(.secondary)
                                .lineLimit(1)
                        }
                        Spacer(minLength: 0)
                        Image(systemName: showModePicker ? "chevron.up" : "chevron.down")
                            .font(.system(size: 10, weight: .semibold))
                            .foregroundColor(.secondary)
                    }
                }
            }
            .buttonStyle(InteractiveTileStyle())
            .disabled(store.daemonOffline)

            // Right Tile: Auto-Share Toggle
            Button(action: { store.setAutoStart(!autoOn) }) {
                ControlCenterCard(tint: autoOn ? .blue : nil, padding: 10) {
                    HStack(spacing: 9) {
                        CircleBadgeIcon(
                            systemName: "bolt.fill",
                            active: autoOn,
                            activeGradient: [.blue, .cyan],
                            size: 30,
                            iconSize: 13
                        )
                        VStack(alignment: .leading, spacing: 1) {
                            Text("Auto-Share")
                                .font(.system(size: 12, weight: .semibold))
                                .foregroundColor(.primary)
                            Text(autoOn ? "On Plug-In" : "Manual")
                                .font(.system(size: 10.5))
                                .foregroundColor(.secondary)
                                .lineLimit(1)
                        }
                        Spacer(minLength: 0)
                    }
                }
            }
            .buttonStyle(InteractiveTileStyle())
            .disabled(store.daemonOffline)
        }
    }

    @ViewBuilder
    private var modeDrawerCard: some View {
        if store.isPhoneToMac {
            let portBinding = Binding<Int>(
                get: { store.phoneProxyPort },
                set: { store.setDirection("phone-to-mac", phonePort: $0) }
            )
            ControlCenterCard(padding: 10) {
                VStack(alignment: .leading, spacing: 8) {
                    Picker("iPhone Port", selection: portBinding) {
                        Text("8888 (Relay)").tag(8888)
                        Text("1082 (Shadow)").tag(1082)
                        Text("1080 (SOCKS)").tag(1080)
                    }
                    .labelsHidden()
                    .pickerStyle(.segmented)

                    Text("Tunnels Mac browsers & apps over USB to your iPhone relay app.")
                        .font(.system(size: 10.5))
                        .foregroundColor(.secondary)

                    HStack {
                        Image(systemName: "terminal")
                            .font(.system(size: 10))
                            .foregroundColor(.secondary)
                        Text("ALL_PROXY=http://\(store.localRelayAddr)")
                            .font(.system(size: 10.5, design: .monospaced))
                            .lineLimit(1)
                        Spacer()
                        Button(store.copiedProxy ? "Copied" : "Copy") {
                            store.copyToClipboard("export ALL_PROXY=http://\(store.localRelayAddr)")
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.mini)
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, 5)
                    .background(Color.primary.opacity(0.05))
                    .cornerRadius(8)
                }
            }
        } else {
            let modeBinding = Binding<String>(
                get: { store.status?.mode ?? "nat" },
                set: { store.setMode($0) }
            )
            ControlCenterCard(padding: 10) {
                VStack(alignment: .leading, spacing: 8) {
                    Picker("Mode", selection: modeBinding) {
                        Text("NAT (All Apps)").tag("nat")
                        Text("Stealth Proxy").tag("proxy")
                        Text("Both").tag("both")
                    }
                    .labelsHidden()
                    .pickerStyle(.segmented)

                    Text(modeDescription(store.status?.mode ?? "nat"))
                        .font(.system(size: 10.5))
                        .foregroundColor(.secondary)

                    if let proxyAddr = store.status?.proxy_addr, !proxyAddr.isEmpty {
                        HStack {
                            Image(systemName: "network")
                                .font(.system(size: 10))
                                .foregroundColor(.secondary)
                            Text(proxyAddr)
                                .font(.system(size: 11, design: .monospaced))
                                .foregroundColor(.primary)
                            Spacer()
                            Button(store.copiedProxy ? "Copied" : "Copy") {
                                store.copyToClipboard(proxyAddr)
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.mini)
                        }
                        .padding(.horizontal, 8)
                        .padding(.vertical, 5)
                        .background(Color.primary.opacity(0.05))
                        .cornerRadius(8)
                    }
                }
            }
        }
    }

    // MARK: - Live Telemetry Strip

    private func telemetryCard(_ st: StatusResponse) -> some View {
        let target = store.isPhoneToMac ? "MacBook" : (store.connectedDeviceCount > 1 ? "Devices" : "iPhone")
        return ControlCenterCard(padding: 10) {
            HStack(spacing: 12) {
                HStack(spacing: 7) {
                    Image(systemName: "arrow.down.circle.fill")
                        .font(.system(size: 15))
                        .foregroundStyle(.blue)
                    VStack(alignment: .leading, spacing: 1) {
                        Text("To \(target)")
                            .font(.system(size: 10))
                            .foregroundColor(.secondary)
                        Text(Formatters.bytes(st.session_bytes_out))
                            .font(.system(size: 12, weight: .semibold).monospacedDigit())
                        Text(Formatters.rate(st.rate_out_bps))
                            .font(.system(size: 10).monospacedDigit())
                            .foregroundColor(.secondary)
                    }
                }

                Spacer()

                Divider()
                    .frame(height: 28)

                Spacer()

                HStack(spacing: 7) {
                    Image(systemName: "arrow.up.circle.fill")
                        .font(.system(size: 15))
                        .foregroundStyle(.teal)
                    VStack(alignment: .leading, spacing: 1) {
                        Text("From \(target)")
                            .font(.system(size: 10))
                            .foregroundColor(.secondary)
                        Text(Formatters.bytes(st.session_bytes_in))
                            .font(.system(size: 12, weight: .semibold).monospacedDigit())
                        Text(Formatters.rate(st.rate_in_bps))
                            .font(.system(size: 10).monospacedDigit())
                            .foregroundColor(.secondary)
                    }
                }
            }
            .padding(.horizontal, 4)
        }
    }

    // MARK: - Collapsible Diagnostics Drawer

    private var diagnosticsCard: some View {
        ControlCenterCard(padding: 10) {
            VStack(alignment: .leading, spacing: 7) {
                HStack {
                    Text("FLIGHT DIAGNOSTICS")
                        .font(.system(size: 10, weight: .semibold))
                        .tracking(0.6)
                        .foregroundColor(.secondary)
                    Spacer()
                    Button("Re-run") { store.loadDiagnostics() }
                        .buttonStyle(.borderless)
                        .font(.system(size: 10.5, weight: .semibold))
                }

                if store.doctorChecks.isEmpty {
                    HStack(spacing: 6) {
                        ProgressView().controlSize(.small).scaleEffect(0.75)
                        Text("Running live checks…")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                } else {
                    ForEach(store.doctorChecks) { check in
                        HStack(alignment: .top, spacing: 7) {
                            Image(systemName: checkIcon(check.status))
                                .foregroundColor(checkColor(check.status))
                                .font(.system(size: 12))
                                .padding(.top, 1)
                            VStack(alignment: .leading, spacing: 1) {
                                Text(check.name)
                                    .font(.system(size: 11.5, weight: .semibold))
                                Text(check.detail)
                                    .font(.system(size: 11))
                                    .foregroundColor(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                                if let hint = check.hint, !hint.isEmpty {
                                    Text(hint)
                                        .font(.system(size: 10))
                                        .foregroundColor(.orange)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                        }
                        .padding(.vertical, 1.5)
                    }
                }
            }
        }
    }

    // MARK: - Minimal Footer Bar

    private var footerBar: some View {
        HStack {
            Button(action: {
                withAnimation(.spring(response: 0.28, dampingFraction: 0.85)) {
                    showDiagnostics.toggle()
                }
                if showDiagnostics { store.loadDiagnostics() }
            }) {
                HStack(spacing: 5) {
                    Image(systemName: "stethoscope")
                        .font(.system(size: 11))
                    Text(showDiagnostics ? "Hide Diagnostics" : "Diagnostics")
                        .font(.system(size: 11.5, weight: .medium))
                    if store.hasDoctorIssue {
                        Circle()
                            .fill(Color.orange)
                            .frame(width: 5, height: 5)
                    }
                }
                .foregroundColor(.secondary)
            }
            .buttonStyle(.borderless)
            .disabled(store.daemonOffline)

            Spacer()

            Button("Quit") {
                NSApplication.shared.terminate(nil)
            }
            .buttonStyle(.borderless)
            .font(.system(size: 11.5, weight: .medium))
            .foregroundColor(.secondary)
        }
        .padding(.horizontal, 4)
        .padding(.top, 2)
    }

    // MARK: - Helpers

    private func modeLabel(_ mode: String) -> String {
        switch mode {
        case "proxy": return "Stealth Proxy"
        case "both": return "NAT + Proxy"
        default: return "NAT · All Apps"
        }
    }

    private func modeIcon(_ mode: String) -> String {
        switch mode {
        case "proxy": return "lock.shield.fill"
        case "both": return "arrow.triangle.branch"
        default: return "network"
        }
    }

    private func modeDescription(_ mode: String) -> String {
        switch mode {
        case "proxy": return "Routes HTTP/HTTPS/SOCKS5 through the MacBook's native TCP stack."
        case "both": return "Full USB internet (all apps) plus local HTTP/SOCKS5 proxy."
        default: return "Shares full internet to all iOS apps with TTL 64 normalization."
        }
    }

    private func checkIcon(_ status: String) -> String {
        switch status {
        case "ok": return "checkmark.circle.fill"
        case "warn": return "exclamationmark.triangle.fill"
        default: return "xmark.circle.fill"
        }
    }

    private func checkColor(_ status: String) -> Color {
        switch status {
        case "ok": return .green
        case "warn": return .orange
        default: return .red
        }
    }
}

// MARK: - Animated Visual Connector Line

private struct BridgeConnector: View {
    let active: Bool
    let color: Color
    @State private var pulse = false

    var body: some View {
        ZStack {
            Capsule()
                .fill(active ? color.opacity(0.22) : Color.primary.opacity(0.10))
                .frame(height: 3)

            if active {
                HStack(spacing: 4) {
                    ForEach(0..<3, id: \.self) { idx in
                        Circle()
                            .fill(color)
                            .frame(width: 4, height: 4)
                            .opacity(pulse ? (idx == 2 ? 1.0 : 0.45) : (idx == 0 ? 1.0 : 0.45))
                    }
                }
                .onAppear {
                    withAnimation(.easeInOut(duration: 0.9).repeatForever(autoreverses: true)) {
                        pulse = true
                    }
                }
                .onDisappear {
                    pulse = false
                }
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.bottom, 26) // Align vertically with the 36pt node circles
    }
}
