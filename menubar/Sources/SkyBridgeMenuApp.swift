import AppKit
import Foundation
import SwiftUI

// MARK: - API Models (mirrors skybridge -json output)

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
        let device_count: Int?
        let devices: [String]?
        let interface_name: String?
        let hardware_port: String?
        let existing_ipv4: String?
        let hotspot_conflict: Bool
        let needs_cdc_activation: Bool
        let tether: TetherInfo?
    }

    struct TetherInfo: Decodable {
        let active: Bool
        let primary_interface: String?
        let devices: [String]?
    }

    struct UpstreamInfo: Decodable {
        let interface: String
        let ipv4: String?
        let gateway: String?
        let online: Bool
        let captive_portal: Bool
        let probe_message: String?
    }

    struct LeaseInfo: Decodable {
        let mac: String
        let ip: String
        let hostname: String?
    }
}

struct DoctorResponse: Decodable {
    let checks: [DoctorCheck]

    struct DoctorCheck: Decodable, Identifiable {
        var id: String { name + detail }
        let name: String
        let status: String // "ok", "warn", "fail"
        let detail: String
        let hint: String?
    }
}

struct LocalUSBProbe {
    var connected: Bool = false
    var deviceCount: Int = 0
    var interfaceName: String = ""
    var hotspotConflict: Bool = false
    var needsCDCActivation: Bool = false
    var summary: String = "Checking USB…"
}

// MARK: - ViewModel

@MainActor
final class BridgeStore: ObservableObject {
    @Published var status: StatusResponse?
    @Published var doctorChecks: [DoctorResponse.DoctorCheck] = []
    @Published var localUSB = LocalUSBProbe()
    @Published var daemonOffline: Bool = false
    @Published var isCheckingUSB: Bool = false
    @Published var isInstalling: Bool = false
    @Published var actionNotice: String?
    @Published var copiedProxy: Bool = false

    private var timer: Timer?
    private var isPolling: Bool = false

    init() {
        refresh()
        timer = Timer.scheduledTimer(withTimeInterval: 2.5, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.refresh() }
        }
    }

    private func resolveCLIPath() -> String? {
        let candidates = [
            "/usr/local/bin/skybridge",
            Bundle.main.resourceURL?.appendingPathComponent("skybridge").path ?? ""
        ]
        for path in candidates where !path.isEmpty && FileManager.default.isExecutableFile(atPath: path) {
            return path
        }
        return nil
    }

    private func resolveInstallScript() -> String? {
        if let res = Bundle.main.resourceURL?.appendingPathComponent("install.sh").path,
           FileManager.default.fileExists(atPath: res) {
            return res
        }
        return nil
    }

    func refresh() {
        guard !isPolling && !isCheckingUSB else { return }
        isPolling = true
        runCLI(["-json", "status"], isBackgroundPoll: true)
    }

    func setSharing(_ on: Bool) {
        runCLI(["-json", on ? "start" : "stop"])
    }

    func setMode(_ mode: String) {
        runCLI(["-json", "mode", mode])
    }

    func setAutoStart(_ on: Bool) {
        runCLI(["-json", "auto", on ? "on" : "off"])
    }

    func checkUSBNow() {
        isCheckingUSB = true
        actionNotice = nil
        Task.detached { [weak self] in
            guard let self else { return }
            if let cli = await self.resolveCLIPath() {
                let (code, data) = Self.exec(cli, ["-json", "check-usb"])
                if code == 0, let decoded = try? JSONDecoder().decode(StatusResponse.self, from: data) {
                    let (dCode, dData) = Self.exec(cli, ["-json", "doctor"])
                    let checks = (dCode == 0 ? (try? JSONDecoder().decode(DoctorResponse.self, from: dData))?.checks : nil) ?? []
                    await MainActor.run {
                        self.status = decoded
                        self.doctorChecks = checks
                        self.daemonOffline = false
                        self.isCheckingUSB = false
                    }
                    return
                }
            }
            // Fallback: directly inspect macOS hardware ports + IOUSB even if skybridged isn't installed yet.
            let probe = Self.probeUSBDirectly()
            await MainActor.run {
                self.localUSB = probe
                self.daemonOffline = true
                self.isCheckingUSB = false
            }
        }
    }

    func loadDiagnostics() {
        Task.detached { [weak self] in
            guard let self else { return }
            guard let cli = await self.resolveCLIPath() else { return }
            let (code, data) = Self.exec(cli, ["-json", "doctor"])
            if code == 0, let decoded = try? JSONDecoder().decode(DoctorResponse.self, from: data) {
                await MainActor.run {
                    self.doctorChecks = decoded.checks
                }
            }
        }
    }

    func installBackgroundHelper() {
        guard let scriptPath = resolveInstallScript() else {
            actionNotice = "Run ./scripts/install.sh in Terminal to install the background agent."
            return
        }
        isInstalling = true
        actionNotice = nil
        Task.detached { [weak self] in
            guard let self else { return }
            let escaped = scriptPath.replacingOccurrences(of: "\"", with: "\\\"")
            let appleScript = "do shell script \"/bin/bash \\\"\(escaped)\\\"\" with administrator privileges"
            let (code, data) = Self.exec("/usr/bin/osascript", ["-e", appleScript])
            let output = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            await MainActor.run {
                self.isInstalling = false
                if code == 0 {
                    self.actionNotice = "Background agent installed and running."
                    self.checkUSBNow()
                } else {
                    self.actionNotice = output.isEmpty ? "Installation canceled." : output
                }
            }
        }
    }

    func copyToClipboard(_ value: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(value, forType: .string)
        copiedProxy = true
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { [weak self] in
            self?.copiedProxy = false
        }
    }

    func openCaptivePortal() {
        if let url = URL(string: "http://captive.apple.com") {
            NSWorkspace.shared.open(url)
        }
    }

    private func runCLI(_ args: [String], isBackgroundPoll: Bool = false) {
        Task.detached { [weak self] in
            guard let self else { return }
            defer {
                if isBackgroundPoll {
                    Task { @MainActor in self.isPolling = false }
                }
            }
            if let cli = await self.resolveCLIPath() {
                let (code, data) = Self.exec(cli, args)
                if code == 0, let decoded = try? JSONDecoder().decode(StatusResponse.self, from: data) {
                    await MainActor.run {
                        self.status = decoded
                        self.daemonOffline = false
                    }
                    return
                }
            }
            let probe = Self.probeUSBDirectly()
            await MainActor.run {
                self.localUSB = probe
                self.daemonOffline = true
            }
        }
    }

    nonisolated private static func exec(_ launchPath: String, _ args: [String]) -> (Int32, Data) {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: launchPath)
        proc.arguments = args
        proc.standardInput = FileHandle.nullDevice
        let pipe = Pipe()
        proc.standardOutput = pipe
        proc.standardError = pipe
        do {
            try proc.run()
            // Drain the pipe BEFORE waitUntilExit() so large outputs never deadlock the 64KB pipe buffer.
            let data = pipe.fileHandleForReading.readDataToEndOfFile()
            proc.waitUntilExit()
            return (proc.terminationStatus, data)
        } catch {
            return (1, Data())
        }
    }

    nonisolated private static func probeUSBDirectly() -> LocalUSBProbe {
        var probe = LocalUSBProbe()
        var hwCount = 0
        let (_, hwData) = exec("/usr/sbin/networksetup", ["-listallhardwareports"])
        let hwText = String(data: hwData, encoding: .utf8) ?? ""
        for block in hwText.components(separatedBy: "\n\n") {
            let lower = block.lowercased()
            if lower.contains("iphone usb") || lower.contains("ipad usb") {
                for line in block.components(separatedBy: "\n") {
                    let trimmed = line.trimmingCharacters(in: .whitespaces)
                    if trimmed.hasPrefix("Device:") {
                        let dev = trimmed.replacingOccurrences(of: "Device:", with: "").trimmingCharacters(in: .whitespaces)
                        hwCount += 1
                        if probe.interfaceName.isEmpty {
                            probe.interfaceName = dev
                        }
                        let (_, ipData) = exec("/usr/sbin/ipconfig", ["getifaddr", dev])
                        let ip = String(data: ipData, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                        if ip.hasPrefix("172.20.10.") {
                            probe.connected = true
                            probe.hotspotConflict = true
                            probe.interfaceName = dev
                            probe.summary = "Personal Hotspot is ON (\(ip)) — turn it OFF on iPhone"
                        }
                    }
                }
            }
        }

        let (_, usbData) = exec("/usr/sbin/ioreg", ["-p", "IOUSB", "-w0"])
        let usbText = String(data: usbData, encoding: .utf8) ?? ""
        var usbCount = 0
        for line in usbText.components(separatedBy: "\n") {
            let lower = line.lowercased()
            if lower.contains("+-o iphone@") || lower.contains("+-o ipad@") {
                usbCount += 1
            }
        }

        let total = max(hwCount, usbCount)
        probe.deviceCount = total
        if probe.hotspotConflict {
            return probe
        }
        if total > 0 {
            probe.connected = true
            probe.needsCDCActivation = true
            probe.summary = total > 1
                ? "\(total) iOS devices detected on USB"
                : "iPhone detected on USB (unlock & tap Trust)"
        } else {
            probe.summary = "No iPhone detected — plug in with a data cable"
        }
        return probe
    }

    var iconName: String {
        if let st = status {
            switch st.state {
            case "active": return "airplane.circle.fill"
            case "conflict", "error": return "exclamationmark.triangle.fill"
            default: return st.usb.usb_connected ? "cable.connector" : "airplane"
            }
        }
        return localUSB.connected ? "cable.connector" : "airplane"
    }
}

// MARK: - Popover UI

@main
struct SkyBridgeMenuApp: App {
    @StateObject private var store = BridgeStore()

    var body: some Scene {
        MenuBarExtra("SkyBridge", systemImage: store.iconName) {
            PopoverContentView(store: store)
        }
        .menuBarExtraStyle(.window)
    }
}

struct PopoverContentView: View {
    @ObservedObject var store: BridgeStore
    @State private var showDiagnostics = false

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            headerSection

            if store.daemonOffline {
                daemonOfflineCard
            }

            sharingToggleCard
            connectivityCard
            modeCard

            if let st = store.status, st.state == "active" || st.session_bytes_in > 0 || st.session_bytes_out > 0 {
                trafficStrip(st)
            }

            if showDiagnostics {
                diagnosticsCard
            }

            if let notice = store.actionNotice {
                Text(notice)
                    .font(.caption)
                    .foregroundColor(.secondary)
            }

            Divider()
            footerSection
        }
        .padding(14)
        .frame(width: 340)
    }

    private var headerSection: some View {
        HStack {
            Image(systemName: "airplane.circle.fill")
                .font(.system(size: 22))
                .foregroundStyle(.blue)
            VStack(alignment: .leading, spacing: 1) {
                Text("SkyBridge")
                    .font(.headline)
                Text("MacBook → iPhone USB")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }
            Spacer()
            statusPill
        }
    }

    private var statusPill: some View {
        let label: String
        let color: Color
        if store.daemonOffline {
            label = "SETUP"
            color = .orange
        } else if let st = store.status {
            switch st.state {
            case "active":
                label = "SHARING"
                color = .green
            case "conflict", "error":
                label = st.state.uppercased()
                color = .red
            case "waiting_usb", "activating_usb", "attaching":
                label = "WAITING"
                color = .orange
            default:
                label = "OFF"
                color = .secondary
            }
        } else {
            label = "…"
            color = .secondary
        }
        return Text(label)
            .font(.system(size: 10, weight: .bold))
            .padding(.horizontal, 8)
            .padding(.vertical, 3)
            .background(color.opacity(0.16))
            .foregroundColor(color)
            .clipShape(Capsule())
    }

    private var daemonOfflineCard: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 6) {
                Image(systemName: "wrench.and.screwdriver.fill")
                    .foregroundColor(.orange)
                Text("Background Agent Not Running")
                    .font(.subheadline.weight(.semibold))
            }
            Text("Install the background helper once so SkyBridge can share Wi-Fi over USB.")
                .font(.caption)
                .foregroundColor(.secondary)
            Button(action: { store.installBackgroundHelper() }) {
                HStack {
                    Spacer()
                    Text(store.isInstalling ? "Installing…" : "Install Background Agent")
                        .fontWeight(.semibold)
                    Spacer()
                }
            }
            .buttonStyle(.borderedProminent)
            .disabled(store.isInstalling)
        }
        .padding(10)
        .background(Color.orange.opacity(0.10))
        .cornerRadius(10)
    }

    private var sharingToggleCard: some View {
        let isOn = Binding<Bool>(
            get: { store.status?.enabled ?? false },
            set: { store.setSharing($0) }
        )
        return HStack {
            VStack(alignment: .leading, spacing: 2) {
                Text("Share Flight Wi-Fi")
                    .font(.subheadline.weight(.semibold))
                Text(sharingSubtitle)
                    .font(.caption)
                    .foregroundColor(.secondary)
                    .lineLimit(2)
            }
            Spacer()
            Toggle("", isOn: isOn)
                .labelsHidden()
                .toggleStyle(.switch)
                .disabled(store.daemonOffline)
        }
        .padding(10)
        .background(Color(NSColor.controlBackgroundColor))
        .cornerRadius(10)
    }

    private var sharingSubtitle: String {
        if store.daemonOffline {
            return "Install helper above to enable"
        }
        guard let st = store.status else { return "Connecting…" }
        if st.state == "active" {
            if let lease = st.lease {
                return "iPhone online at \(lease.ip)"
            }
            return "Sharing via \(st.upstream.interface.isEmpty ? "Wi-Fi" : st.upstream.interface) (TTL=64)"
        }
        if let err = st.last_error, !err.isEmpty {
            return err
        }
        return st.enabled ? "Waiting for iPhone USB cable…" : "Toggle on when ready on your flight"
    }

    private var connectivityCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            // Row 1: iPhone USB status + Check USB button
            HStack(spacing: 8) {
                Circle()
                    .fill(usbDotColor)
                    .frame(width: 9, height: 9)
                VStack(alignment: .leading, spacing: 1) {
                    Text(usbTitle)
                        .font(.subheadline.weight(.medium))
                    Text(usbDetail)
                        .font(.caption)
                        .foregroundColor(.secondary)
                        .lineLimit(2)
                }
                Spacer()
                Button(action: { store.checkUSBNow() }) {
                    Text(store.isCheckingUSB ? "Checking…" : "Check USB")
                        .font(.caption.weight(.semibold))
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(store.isCheckingUSB)
            }

            Divider()

            // Row 2: Upstream Wi-Fi + Captive Portal / Diagnostics button
            HStack(spacing: 8) {
                Circle()
                    .fill(wifiDotColor)
                    .frame(width: 9, height: 9)
                VStack(alignment: .leading, spacing: 1) {
                    Text(wifiTitle)
                        .font(.subheadline.weight(.medium))
                    Text(wifiDetail)
                        .font(.caption)
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                }
                Spacer()
                if store.status?.upstream.captive_portal == true {
                    Button("Portal") { store.openCaptivePortal() }
                        .buttonStyle(.borderedProminent)
                        .controlSize(.small)
                } else {
                    Button(showDiagnostics ? "Hide" : "Doctor") {
                        showDiagnostics.toggle()
                        if showDiagnostics { store.loadDiagnostics() }
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(store.daemonOffline)
                }
            }
        }
        .padding(10)
        .background(Color(NSColor.controlBackgroundColor))
        .cornerRadius(10)
    }

    private var usbDotColor: Color {
        if let st = store.status {
            if st.usb.hotspot_conflict { return .red }
            if st.usb.usb_connected { return .green }
            return .gray
        }
        if store.localUSB.hotspotConflict { return .red }
        if store.localUSB.connected { return .green }
        return .gray
    }

    private var connectedDeviceCount: Int {
        if let st = store.status {
            if let c = st.usb.device_count, c > 0 { return c }
            return st.usb.usb_connected ? 1 : 0
        }
        return store.localUSB.deviceCount
    }

    private var usbTitle: String {
        let count = connectedDeviceCount
        if let st = store.status {
            if st.usb.hotspot_conflict { return "Personal Hotspot Conflict" }
            if st.usb.usb_connected {
                if st.state == "active" {
                    return count > 1 ? "\(count) Devices Tethered (USB)" : "iPhone Tethered (USB)"
                }
                if count > 1 {
                    return "\(count) Devices Connected (USB)"
                }
                if let dev = st.usb.interface_name, !dev.isEmpty {
                    return "iPhone Connected (\(dev))"
                }
                return "iPhone Connected (USB)"
            }
            return "No iPhone Detected"
        }
        if store.localUSB.hotspotConflict { return "Personal Hotspot Conflict" }
        if store.localUSB.connected {
            return count > 1 ? "\(count) Devices Connected (USB)" : "iPhone Connected (USB)"
        }
        return "No iPhone Detected"
    }

    private var usbDetail: String {
        let count = connectedDeviceCount
        if let st = store.status {
            if st.usb.hotspot_conflict {
                return "Turn OFF Personal Hotspot on iPhone"
            }
            if let lease = st.lease {
                return "IP \(lease.ip) · \(lease.hostname ?? "iPhone Ethernet")"
            }
            if st.usb.usb_connected {
                let names = (st.usb.devices ?? []).filter { !$0.isEmpty }
                if st.state == "active" {
                    if !names.isEmpty && count > 1 {
                        return "\(names.joined(separator: ", ")) · Airplane Mode works"
                    }
                    return "Internet shared over USB (Airplane Mode works)"
                }
                return count > 1
                    ? "\(count) cables ready — flip Share Flight Wi-Fi ON"
                    : "Cable ready — flip Share Flight Wi-Fi ON"
            }
            return "Plug in 1 or more iPhones with data USB cables"
        }
        return store.localUSB.summary
    }

    private var wifiDotColor: Color {
        guard let up = store.status?.upstream, !up.interface.isEmpty else { return .gray }
        if up.online { return .green }
        if up.captive_portal { return .orange }
        return .red
    }

    private var wifiTitle: String {
        guard let up = store.status?.upstream, !up.interface.isEmpty else { return "Upstream Wi-Fi" }
        if up.online { return "Wi-Fi Online (\(up.interface))" }
        if up.captive_portal { return "Captive Portal (\(up.interface))" }
        return "Wi-Fi Offline (\(up.interface))"
    }

    private var wifiDetail: String {
        guard let up = store.status?.upstream, !up.interface.isEmpty else {
            return "Click Check USB to test Wi-Fi"
        }
        if up.captive_portal { return "Sign in to airline Wi-Fi in browser" }
        return "IP \(up.ipv4 ?? "—")"
    }

    private var modeCard: some View {
        let modeBinding = Binding<String>(
            get: { store.status?.mode ?? "nat" },
            set: { store.setMode($0) }
        )
        return VStack(alignment: .leading, spacing: 6) {
            Text("Routing Mode")
                .font(.caption.weight(.semibold))
                .foregroundColor(.secondary)
            Picker("Mode", selection: modeBinding) {
                Text("NAT (All Apps)").tag("nat")
                Text("Stealth Proxy").tag("proxy")
                Text("Both").tag("both")
            }
            .labelsHidden()
            .pickerStyle(.segmented)
            .disabled(store.daemonOffline)

            if let proxyAddr = store.status?.proxy_addr, !proxyAddr.isEmpty {
                HStack {
                    Text("Proxy: \(proxyAddr)")
                        .font(.caption.monospaced())
                        .foregroundColor(.secondary)
                    Spacer()
                    Button(store.copiedProxy ? "Copied!" : "Copy") {
                        store.copyToClipboard(proxyAddr)
                    }
                    .buttonStyle(.borderless)
                    .font(.caption.weight(.semibold))
                }
            }
        }
        .padding(10)
        .background(Color(NSColor.controlBackgroundColor))
        .cornerRadius(10)
    }

    private func trafficStrip(_ st: StatusResponse) -> some View {
        let target = connectedDeviceCount > 1 ? "iPhones" : "iPhone"
        return HStack {
            VStack(alignment: .leading, spacing: 2) {
                Text("↓ To \(target)")
                    .font(.caption2)
                    .foregroundColor(.secondary)
                Text("\(formatBytes(st.session_bytes_out)) (\(formatBytes(UInt64(max(0, st.rate_out_bps))))/s)")
                    .font(.caption.monospacedDigit().weight(.semibold))
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 2) {
                Text("↑ From \(target)")
                    .font(.caption2)
                    .foregroundColor(.secondary)
                Text("\(formatBytes(st.session_bytes_in)) (\(formatBytes(UInt64(max(0, st.rate_in_bps))))/s)")
                    .font(.caption.monospacedDigit().weight(.semibold))
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(Color(NSColor.controlBackgroundColor))
        .cornerRadius(10)
    }

    private var diagnosticsCard: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Flight & USB Diagnostics")
                .font(.caption.weight(.semibold))
                .foregroundColor(.secondary)
            if store.doctorChecks.isEmpty {
                Text("Running checks…")
                    .font(.caption)
                    .foregroundColor(.secondary)
            } else {
                ForEach(store.doctorChecks) { check in
                    HStack(alignment: .top, spacing: 6) {
                        Image(systemName: check.status == "ok" ? "checkmark.circle.fill" : (check.status == "warn" ? "exclamationmark.circle.fill" : "xmark.circle.fill"))
                            .foregroundColor(check.status == "ok" ? .green : (check.status == "warn" ? .orange : .red))
                            .font(.caption)
                        VStack(alignment: .leading, spacing: 1) {
                            Text("\(check.name): \(check.detail)")
                                .font(.caption)
                            if let hint = check.hint, !hint.isEmpty {
                                Text(hint)
                                    .font(.caption2)
                                    .foregroundColor(.secondary)
                            }
                        }
                    }
                }
            }
        }
        .padding(10)
        .background(Color(NSColor.controlBackgroundColor))
        .cornerRadius(10)
    }

    private var footerSection: some View {
        let autoBinding = Binding<Bool>(
            get: { store.status?.auto_start ?? false },
            set: { store.setAutoStart($0) }
        )
        return HStack {
            Toggle("Auto-share on plug-in", isOn: autoBinding)
                .toggleStyle(.checkbox)
                .font(.caption)
                .disabled(store.daemonOffline)
            Spacer()
            Button("Quit") {
                NSApplication.shared.terminate(nil)
            }
            .buttonStyle(.borderless)
            .font(.caption)
            .foregroundColor(.secondary)
        }
    }

    private func formatBytes(_ bytes: UInt64) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(bytes), countStyle: .binary)
    }
}
