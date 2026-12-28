import SwiftUI
import UIKit

@main
struct SkyBridgeRelayApp: App {
    var body: some Scene {
        WindowGroup {
            RelayDashboardView()
                .preferredColorScheme(.dark)
        }
    }
}

struct RelayDashboardView: View {
    @StateObject private var server = RelayServer()
    @State private var keepScreenAwake: Bool = true

    var body: some View {
        ZStack {
            LinearGradient(
                colors: [
                    Color(red: 0.08, green: 0.14, blue: 0.24),
                    Color(red: 0.05, green: 0.08, blue: 0.14),
                    Color(red: 0.03, green: 0.05, blue: 0.09)
                ],
                startPoint: .topLeading,
                endPoint: .bottomTrailing
            )
            .ignoresSafeArea()

            ScrollView {
                VStack(spacing: 14) {
                    heroCard
                    bridgeCard
                    controlsRow
                    telemetryCard
                    instructionsCard
                }
                .padding(.horizontal, 18)
                .padding(.vertical, 20)
            }
        }
        .onAppear {
            if ProcessInfo.processInfo.arguments.contains("--autostart") && !server.isRunning {
                server.start()
            }
        }
        .onChange(of: server.isRunning) {
            UIApplication.shared.isIdleTimerDisabled = server.isRunning && keepScreenAwake
        }
        .onChange(of: keepScreenAwake) {
            UIApplication.shared.isIdleTimerDisabled = server.isRunning && keepScreenAwake
        }
        .onDisappear {
            UIApplication.shared.isIdleTimerDisabled = false
        }
    }

    // MARK: 1. Hero Power Card

    private var heroCard: some View {
        let isOn = Binding<Bool>(
            get: { server.isRunning },
            set: { $0 ? server.start() : server.stop() }
        )

        return glassCard(
            tint: server.isRunning ? Color(red: 0.06, green: 0.73, blue: 0.50).opacity(0.14) : nil,
            borderTint: server.isRunning ? Color(red: 0.16, green: 0.82, blue: 0.52).opacity(0.42) : nil
        ) {
            HStack(spacing: 14) {
                ZStack {
                    Circle()
                        .fill(
                            server.isRunning
                                ? LinearGradient(colors: [Color(red: 0.06, green: 0.74, blue: 0.50), Color(red: 0.05, green: 0.65, blue: 0.91)], startPoint: .topLeading, endPoint: .bottomTrailing)
                                : LinearGradient(colors: [Color.white.opacity(0.12), Color.white.opacity(0.08)], startPoint: .topLeading, endPoint: .bottomTrailing)
                        )
                        .shadow(color: server.isRunning ? Color.green.opacity(0.35) : .clear, radius: 8, y: 2)
                    Image(systemName: "airplane")
                        .font(.system(size: 20, weight: .semibold))
                        .foregroundStyle(server.isRunning ? .white : .secondary)
                }
                .frame(width: 48, height: 48)

                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 7) {
                        Text("SkyBridge Relay")
                            .font(.system(size: 17, weight: .semibold))
                        statusBadge
                    }
                    subtitleView
                }

                Spacer(minLength: 4)

                Toggle("", isOn: isOn)
                    .labelsHidden()
                    .tint(.green)
            }
        }
    }

    private var statusBadge: some View {
        HStack(spacing: 4) {
            if server.isRunning {
                Circle()
                    .fill(Color(red: 0.20, green: 0.88, blue: 0.56))
                    .frame(width: 6, height: 6)
            }
            Text(server.isRunning ? "LIVE" : "OFF")
                .font(.system(size: 10, weight: .bold))
                .tracking(0.5)
        }
        .foregroundStyle(server.isRunning ? Color(red: 0.20, green: 0.88, blue: 0.56) : .secondary)
        .padding(.horizontal, 8)
        .padding(.vertical, 3)
        .background((server.isRunning ? Color.green.opacity(0.20) : Color.white.opacity(0.09)), in: Capsule())
    }

    @ViewBuilder
    private var subtitleView: some View {
        if let err = server.lastError {
            Text(err)
                .font(.system(size: 12))
                .foregroundStyle(.red)
                .lineLimit(2)
        } else if server.isRunning, let started = server.startedAt {
            TimelineView(.periodic(from: .now, by: 1)) { ctx in
                Text("Live \(formatDuration(Int(ctx.date.timeIntervalSince(started)))) · Port \(server.port)")
                    .font(.system(size: 12.5).monospacedDigit())
                    .foregroundStyle(.secondary)
            }
        } else {
            Text("Share iPhone Wi-Fi → MacBook USB")
                .font(.system(size: 12.5))
                .foregroundStyle(.secondary)
        }
    }

    // MARK: 2. Bridge Visual

    private var bridgeCard: some View {
        glassCard {
            VStack(alignment: .leading, spacing: 14) {
                HStack {
                    Text("USB RELAY BRIDGE")
                        .font(.system(size: 11, weight: .semibold))
                        .tracking(0.7)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Text(server.wifiConnected ? "Wi-Fi Ready" : "Wi-Fi Off")
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(server.wifiConnected ? Color(red: 0.20, green: 0.88, blue: 0.56) : .orange)
                        .padding(.horizontal, 9)
                        .padding(.vertical, 3.5)
                        .background(Color.white.opacity(0.08), in: Capsule())
                }

                HStack(spacing: 8) {
                    nodeView(
                        icon: "wifi",
                        title: "Wi-Fi",
                        sub: server.wifiConnected ? "Online" : "Connect",
                        active: server.wifiConnected,
                        colors: [.blue, .cyan]
                    )

                    connectorLine(active: server.isRunning && server.wifiConnected, color: .cyan)

                    nodeView(
                        icon: "iphone",
                        title: "iPhone",
                        sub: ":\(server.port)",
                        active: server.isRunning,
                        colors: [.indigo, .blue]
                    )

                    connectorLine(active: server.isRunning && server.activeConnections > 0, color: .green)

                    nodeView(
                        icon: "laptopcomputer",
                        title: "MacBook",
                        sub: server.activeConnections > 0 ? "\(server.activeConnections) active" : (server.isRunning ? "USB Ready" : "Idle"),
                        active: server.isRunning,
                        colors: [Color(red: 0.06, green: 0.74, blue: 0.50), .teal]
                    )
                }
            }
        }
    }

    private func nodeView(icon: String, title: String, sub: String, active: Bool, colors: [Color]) -> some View {
        VStack(spacing: 5) {
            ZStack {
                Circle()
                    .fill(
                        active
                            ? LinearGradient(colors: colors, startPoint: .topLeading, endPoint: .bottomTrailing)
                            : LinearGradient(colors: [Color.white.opacity(0.11), Color.white.opacity(0.08)], startPoint: .topLeading, endPoint: .bottomTrailing)
                    )
                    .shadow(color: active ? (colors.first?.opacity(0.35) ?? .clear) : .clear, radius: 6, y: 2)
                Image(systemName: icon)
                    .font(.system(size: 16, weight: .semibold))
                    .foregroundStyle(active ? .white : .secondary)
            }
            .frame(width: 42, height: 42)

            Text(title)
                .font(.system(size: 12, weight: .semibold))
            Text(sub)
                .font(.system(size: 11).monospacedDigit())
                .foregroundStyle(.secondary)
        }
        .frame(width: 78)
    }

    private func connectorLine(active: Bool, color: Color) -> some View {
        Capsule()
            .fill(active ? color.opacity(0.55) : Color.white.opacity(0.12))
            .frame(height: 3.5)
            .padding(.bottom, 22)
    }

    // MARK: 3. Utility Tiles (Port & Keep Awake)

    private var controlsRow: some View {
        HStack(spacing: 12) {
            Menu {
                Button("8888 (Default)") { server.setPort(8888) }
                Button("1082 (Shadowrocket)") { server.setPort(1082) }
                Button("1080 (SOCKS5)") { server.setPort(1080) }
            } label: {
                glassCard(padding: 12) {
                    HStack(spacing: 10) {
                        ZStack {
                            Circle()
                                .fill(LinearGradient(colors: [.blue, .cyan], startPoint: .topLeading, endPoint: .bottomTrailing))
                            Image(systemName: "network")
                                .font(.system(size: 14, weight: .semibold))
                                .foregroundStyle(.white)
                        }
                        .frame(width: 34, height: 34)

                        VStack(alignment: .leading, spacing: 2) {
                            Text("Relay Port")
                                .font(.system(size: 13, weight: .semibold))
                                .foregroundStyle(.primary)
                            Text("127.0.0.1:\(server.port)")
                                .font(.system(size: 11.5).monospacedDigit())
                                .foregroundStyle(.secondary)
                        }
                        Spacer(minLength: 0)
                    }
                }
            }

            Button {
                keepScreenAwake.toggle()
            } label: {
                glassCard(
                    borderTint: keepScreenAwake ? Color.blue.opacity(0.4) : nil,
                    padding: 12
                ) {
                    HStack(spacing: 10) {
                        ZStack {
                            Circle()
                                .fill(
                                    keepScreenAwake
                                        ? LinearGradient(colors: [.blue, .cyan], startPoint: .topLeading, endPoint: .bottomTrailing)
                                        : LinearGradient(colors: [Color.white.opacity(0.11), Color.white.opacity(0.08)], startPoint: .topLeading, endPoint: .bottomTrailing)
                                )
                            Image(systemName: "sun.max.fill")
                                .font(.system(size: 14, weight: .semibold))
                                .foregroundStyle(keepScreenAwake ? .white : .secondary)
                        }
                        .frame(width: 34, height: 34)

                        VStack(alignment: .leading, spacing: 2) {
                            Text("Stay Awake")
                                .font(.system(size: 13, weight: .semibold))
                                .foregroundStyle(.primary)
                            Text(keepScreenAwake ? "On" : "Off")
                                .font(.system(size: 11.5))
                                .foregroundStyle(.secondary)
                        }
                        Spacer(minLength: 0)
                    }
                }
            }
            .buttonStyle(.plain)
        }
    }

    // MARK: 4. Telemetry Strip

    private var telemetryCard: some View {
        glassCard(padding: 14) {
            HStack {
                HStack(spacing: 10) {
                    Image(systemName: "arrow.down.circle.fill")
                        .font(.system(size: 20))
                        .foregroundStyle(.blue)
                    VStack(alignment: .leading, spacing: 2) {
                        Text("To MacBook")
                            .font(.system(size: 11))
                            .foregroundStyle(.secondary)
                        Text(formatBytes(server.bytesToMac))
                            .font(.system(size: 14, weight: .semibold).monospacedDigit())
                    }
                }
                Spacer()
                Rectangle()
                    .fill(Color.white.opacity(0.12))
                    .frame(width: 1, height: 30)
                Spacer()
                HStack(spacing: 10) {
                    Image(systemName: "arrow.up.circle.fill")
                        .font(.system(size: 20))
                        .foregroundStyle(.teal)
                    VStack(alignment: .leading, spacing: 2) {
                        Text("From MacBook")
                            .font(.system(size: 11))
                            .foregroundStyle(.secondary)
                        Text(formatBytes(server.bytesFromMac))
                            .font(.system(size: 14, weight: .semibold).monospacedDigit())
                    }
                }
            }
        }
    }

    // MARK: 5. Quick Flight Guide

    private var instructionsCard: some View {
        glassCard(padding: 14) {
            VStack(alignment: .leading, spacing: 8) {
                Text("HOW TO USE IN-FLIGHT")
                    .font(.system(size: 11, weight: .semibold))
                    .tracking(0.7)
                    .foregroundStyle(.secondary)

                stepRow("1", "Connect your iPhone to in-flight Wi-Fi (Airplane Mode ON is fine).")
                stepRow("2", "Plug into your MacBook with a USB cable and turn SkyBridge Relay ON above.")
                stepRow("3", "On your MacBook, open SkyBridge in the menu bar, pick iPhone → Mac, and flip ON.")
            }
        }
    }

    private func stepRow(_ num: String, _ text: String) -> some View {
        HStack(alignment: .top, spacing: 9) {
            Text(num)
                .font(.system(size: 11, weight: .bold))
                .frame(width: 20, height: 20)
                .background(Color.white.opacity(0.10), in: Circle())
            Text(text)
                .font(.system(size: 12.5))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    // MARK: Helpers

    private func glassCard<Content: View>(
        tint: Color? = nil,
        borderTint: Color? = nil,
        padding: CGFloat = 14,
        @ViewBuilder content: () -> Content
    ) -> some View {
        content()
            .padding(padding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(
                RoundedRectangle(cornerRadius: 16, style: .continuous)
                    .fill(tint ?? Color.white.opacity(0.07))
            )
            .overlay(
                RoundedRectangle(cornerRadius: 16, style: .continuous)
                    .strokeBorder(borderTint ?? Color.white.opacity(0.11), lineWidth: 0.75)
            )
    }

    private func formatBytes(_ b: UInt64) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(b), countStyle: .binary)
    }

    private func formatDuration(_ s: Int) -> String {
        let secs = max(0, s)
        let h = secs / 3600
        let m = (secs % 3600) / 60
        let r = secs % 60
        if h > 0 { return String(format: "%d:%02d:%02d", h, m, r) }
        return String(format: "%02d:%02d", m, r)
    }
}
