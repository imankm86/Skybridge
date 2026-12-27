import SwiftUI
import Foundation

struct StatusResponse: Decodable {
    let state: String
    let enabled: Bool
    let auto_start: Bool
    let mode: String
    let host_ip: String
    let client_ip: String
    let proxy_addr: String?
    let wpad_url: String?
    let pf_active: Bool
    let session_bytes_in: UInt64
    let session_bytes_out: UInt64
    let rate_in_bps: Double
    let rate_out_bps: Double
    let last_error: String?
    let usb: USBInfo
    let upstream: UpstreamInfo
    let lease: LeaseInfo?

    struct USBInfo: Decodable {
        let usb_connected: Bool
        let interface_name: String?
        let hotspot_conflict: Bool
    }

    struct UpstreamInfo: Decodable {
        let interface: String
        let ipv4: String?
        let online: Bool
        let captive_portal: Bool
    }

    struct LeaseInfo: Decodable {
        let ip: String
        let hostname: String?
    }
}

@MainActor
final class BridgeStore: ObservableObject {
    @Published var status: StatusResponse?
    @Published var errorMessage: String?

    private let cliPath = "/usr/local/bin/skybridge"
    private var timer: Timer?

    init() {
        refresh()
        timer = Timer.scheduledTimer(withTimeInterval: 3.0, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.refresh() }
        }
    }

    func refresh() {
        runCLI(["-json", "status"])
    }

    func toggle() {
        runCLI(["-json", "toggle"])
    }

    func setMode(_ mode: String) {
        runCLI(["-json", "mode", mode])
    }

    func toggleAuto() {
        let next = (status?.auto_start ?? false) ? "off" : "on"
        runCLI(["-json", "auto", next])
    }

    private func runCLI(_ args: [String]) {
        Task.detached { [cliPath] in
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: cliPath)
            proc.arguments = args
            let pipe = Pipe()
            proc.standardOutput = pipe
            proc.standardError = pipe
            do {
                try proc.run()
                proc.waitUntilExit()
                let data = pipe.fileHandleForReading.readDataToEndOfFile()
                if proc.terminationStatus == 0,
                   let decoded = try? JSONDecoder().decode(StatusResponse.self, from: data) {
                    await MainActor.run {
                        self.status = decoded
                        self.errorMessage = nil
                    }
                } else {
                    let msg = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines)
                    await MainActor.run {
                        self.errorMessage = msg?.isEmpty == false ? msg : "Daemon unreachable"
                    }
                }
            } catch {
                await MainActor.run {
                    self.errorMessage = "Install skybridge CLI at /usr/local/bin/skybridge"
                }
            }
        }
    }

    var iconName: String {
        switch status?.state {
        case "active": return "airplane.circle.fill"
        case "conflict", "error": return "exclamationmark.triangle.fill"
        default: return "airplane"
        }
    }
}

@main
struct SkyBridgeMenuApp: App {
    @StateObject private var store = BridgeStore()

    var body: some Scene {
        MenuBarExtra("SkyBridge", systemImage: store.iconName) {
            if let st = store.status {
                Text("State: \(st.state.uppercased())")
                    .font(.headline)
                if let lease = st.lease {
                    Text("iPhone: \(lease.ip) (\(lease.hostname ?? "USB"))")
                } else if st.usb.usb_connected {
                    Text("iPhone USB: \(st.usb.interface_name ?? "activating...")")
                } else {
                    Text("iPhone: Not Connected")
                }

                if !st.upstream.interface.isEmpty {
                    let netState = st.upstream.online ? "Online" : (st.upstream.captive_portal ? "Captive Portal" : "Offline")
                    Text("Wi-Fi (\(st.upstream.interface)): \(netState)")
                }

                if st.session_bytes_in > 0 || st.session_bytes_out > 0 {
                    Text("Session: ↓ \(formatBytes(st.session_bytes_out))  ↑ \(formatBytes(st.session_bytes_in))")
                        .font(.caption)
                }

                if let err = st.last_error, !err.isEmpty {
                    Text(err).foregroundColor(.red).font(.caption)
                }

                Divider()

                Button(st.enabled ? "Stop Flight Sharing" : "Start Flight Sharing") {
                    store.toggle()
                }

                Menu("Mode: \(st.mode.uppercased())") {
                    Button("NAT + TTL=64 (All Apps)") { store.setMode("nat") }
                    Button("Stealth Proxy (HTTP/SOCKS5)") { store.setMode("proxy") }
                    Button("Both (NAT + Proxy)") { store.setMode("both") }
                }

                Button(st.auto_start ? "✓ Auto-Start on Plug-In" : "Auto-Start on Plug-In") {
                    store.toggleAuto()
                }
            } else {
                Text(store.errorMessage ?? "Connecting to skybridged...")
            }

            Divider()
            Button("Refresh") { store.refresh() }
            Button("Quit Menu Bar") { NSApplication.shared.terminate(nil) }
        }
    }

    private func formatBytes(_ bytes: UInt64) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(bytes), countStyle: .binary)
    }
}
