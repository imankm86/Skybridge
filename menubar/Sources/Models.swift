import Foundation

// MARK: - API Models (mirrors `skybridge -json` output)

struct StatusResponse: Decodable {
    let state: String
    let enabled: Bool
    let auto_start: Bool
    let direction: String?
    let phone_proxy_port: Int?
    let local_relay_addr: String?
    let phone_proxy_reachable: Bool?
    let sys_proxy_active: Bool?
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
    let started_at: String?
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

    var startedDate: Date? {
        guard let raw = started_at, !raw.isEmpty else { return nil }
        let withFrac = ISO8601DateFormatter()
        withFrac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = withFrac.date(from: raw) { return d }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: raw)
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
    var devices: [String] = []
    var interfaceName: String = ""
    var hotspotConflict: Bool = false
    var needsCDCActivation: Bool = false
    var summary: String = "Checking USB…"
}

// MARK: - Formatters

enum Formatters {
    static func bytes(_ count: UInt64) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .binary)
    }

    static func rate(_ bps: Double) -> String {
        let safe = UInt64(max(0, bps))
        return "\(bytes(safe))/s"
    }

    static func elapsed(since start: Date, now: Date) -> String {
        let secs = max(0, Int(now.timeIntervalSince(start)))
        let h = secs / 3600
        let m = (secs % 3600) / 60
        let s = secs % 60
        if h > 0 {
            return String(format: "%dh %02dm", h, m)
        }
        return String(format: "%02d:%02d", m, s)
    }
}
