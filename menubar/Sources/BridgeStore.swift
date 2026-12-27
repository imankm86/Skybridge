import AppKit
import Foundation
import SwiftUI

@MainActor
final class BridgeStore: ObservableObject {
    @Published var status: StatusResponse?
    @Published var doctorChecks: [DoctorResponse.DoctorCheck] = []
    @Published var localUSB = LocalUSBProbe()
    @Published var daemonOffline: Bool = false
    @Published var isCheckingUSB: Bool = false
    @Published var isInstalling: Bool = false
    @Published var isToggling: Bool = false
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
        guard !isPolling && !isCheckingUSB && !isToggling else { return }
        isPolling = true
        runCLI(["-json", "status"], isBackgroundPoll: true)
    }

    func setSharing(_ on: Bool) {
        isToggling = true
        actionNotice = nil
        Task.detached { [weak self] in
            guard let self else { return }
            defer {
                Task { @MainActor in self.isToggling = false }
            }
            if let cli = await self.resolveCLIPath() {
                let (code, data) = Self.exec(cli, ["-json", on ? "start" : "stop"])
                if code == 0, let decoded = try? JSONDecoder().decode(StatusResponse.self, from: data) {
                    await MainActor.run {
                        withAnimation(.spring(response: 0.32, dampingFraction: 0.85)) {
                            self.status = decoded
                            self.daemonOffline = false
                        }
                    }
                    return
                }
            }
            await MainActor.run {
                self.daemonOffline = true
            }
        }
    }

    func setMode(_ mode: String) {
        runCLI(["-json", "mode", mode])
    }

    func setDirection(_ direction: String, phonePort: Int? = nil) {
        var args = ["-json", "direction", direction]
        if let port = phonePort, port > 0 {
            args.append(String(port))
        }
        runCLI(args)
    }

    func cycleMode() {
        let order = ["nat", "proxy", "both"]
        let cur = status?.mode ?? "nat"
        let idx = order.firstIndex(of: cur) ?? 0
        let next = order[(idx + 1) % order.count]
        setMode(next)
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
                        withAnimation(.easeInOut(duration: 0.2)) {
                            self.status = decoded
                            self.doctorChecks = checks
                            self.daemonOffline = false
                            self.isCheckingUSB = false
                        }
                    }
                    return
                }
            }
            let probe = Self.probeUSBDirectly()
            await MainActor.run {
                withAnimation(.easeInOut(duration: 0.2)) {
                    self.localUSB = probe
                    self.daemonOffline = true
                    self.isCheckingUSB = false
                }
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
                    withAnimation(.easeInOut(duration: 0.2)) {
                        self.doctorChecks = decoded.checks
                    }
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
        Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 1_500_000_000)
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
                        withAnimation(.easeInOut(duration: 0.2)) {
                            self.status = decoded
                            self.daemonOffline = false
                        }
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
            let data = pipe.fileHandleForReading.readDataToEndOfFile()
            proc.waitUntilExit()
            return (proc.terminationStatus, data)
        } catch {
            return (1, Data())
        }
    }

    nonisolated private static func probeUSBDirectly() -> LocalUSBProbe {
        var probe = LocalUSBProbe()
        var hwDevices: [String] = []
        let (_, hwData) = exec("/usr/sbin/networksetup", ["-listallhardwareports"])
        let hwText = String(data: hwData, encoding: .utf8) ?? ""
        for block in hwText.components(separatedBy: "\n\n") {
            let lower = block.lowercased()
            if lower.contains("iphone usb") || lower.contains("ipad usb") {
                for line in block.components(separatedBy: "\n") {
                    let trimmed = line.trimmingCharacters(in: .whitespaces)
                    if trimmed.hasPrefix("Device:") {
                        let dev = trimmed.replacingOccurrences(of: "Device:", with: "").trimmingCharacters(in: .whitespaces)
                        hwDevices.append(dev)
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
        var usbNames: [String] = []
        for line in usbText.components(separatedBy: "\n") {
            let lower = line.lowercased()
            if lower.contains("+-o iphone@") {
                usbNames.append("iPhone")
            } else if lower.contains("+-o ipad@") {
                usbNames.append("iPad")
            }
        }

        let total = max(hwDevices.count, usbNames.count)
        probe.deviceCount = total
        probe.devices = !usbNames.isEmpty ? usbNames : hwDevices
        if probe.hotspotConflict {
            return probe
        }
        if total > 0 {
            probe.connected = true
            probe.needsCDCActivation = true
            probe.summary = total > 1
                ? "\(total) Apple devices detected on USB"
                : "iPhone ready on USB"
        } else {
            probe.summary = "No iPhone detected — plug in with a data cable"
        }
        return probe
    }

    // MARK: - Derived UI Properties

    var isSharingActive: Bool {
        status?.state == "active"
    }

    var isPhoneToMac: Bool {
        status?.direction == "phone_to_mac"
    }

    var phoneProxyPort: Int {
        let p = status?.phone_proxy_port ?? 8888
        return p > 0 ? p : 8888
    }

    var localRelayAddr: String {
        if let addr = status?.local_relay_addr, !addr.isEmpty {
            return addr
        }
        return "127.0.0.1:10888"
    }

    var isPhoneProxyReachable: Bool {
        status?.phone_proxy_reachable ?? false
    }

    var isSysProxyActive: Bool {
        status?.sys_proxy_active ?? false
    }

    var connectedDeviceCount: Int {
        if let st = status {
            if let c = st.usb.device_count, c > 0 { return c }
            return st.usb.usb_connected ? 1 : 0
        }
        return localUSB.deviceCount
    }

    var connectedDeviceLabels: [String] {
        if let st = status {
            let raw = (st.usb.devices ?? []).filter { !$0.isEmpty }
            if !raw.isEmpty { return raw }
            if st.usb.usb_connected {
                if let lease = st.lease, let host = lease.hostname, !host.isEmpty {
                    return [host]
                }
                if let dev = st.usb.interface_name, !dev.isEmpty {
                    return ["iPhone (\(dev))"]
                }
                return ["iPhone"]
            }
            return []
        }
        return localUSB.devices
    }

    var hasUSBConflict: Bool {
        status?.usb.hotspot_conflict ?? localUSB.hotspotConflict
    }

    var hasUSBConnected: Bool {
        status?.usb.usb_connected ?? localUSB.connected
    }

    var hasDoctorIssue: Bool {
        doctorChecks.contains { $0.status == "fail" || $0.status == "warn" }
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
