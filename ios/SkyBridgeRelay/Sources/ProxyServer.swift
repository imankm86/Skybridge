import Foundation
import Network
import Combine

/// Zero-dependency dual HTTP/HTTPS CONNECT + SOCKS5 proxy built on Apple's Network.framework.
/// Listens on localhost so macOS SkyBridge can tunnel straight to it over USB via /var/run/usbmuxd.
@MainActor
final class RelayServer: ObservableObject {
    @Published var isRunning: Bool = false
    @Published var port: UInt16 = 8888
    @Published var wifiConnected: Bool = false
    @Published var activeConnections: Int = 0
    @Published var totalConnections: UInt64 = 0
    @Published var bytesToMac: UInt64 = 0
    @Published var bytesFromMac: UInt64 = 0
    @Published var startedAt: Date?
    @Published var lastError: String?

    private let listenerQueue = DispatchQueue(label: "com.skybridge.relay.listener", qos: .userInitiated)
    private let cleanupQueue = DispatchQueue(label: "com.skybridge.relay.cleanup", qos: .utility)
    private var listener: NWListener?
    private var runGeneration: UInt64 = 0
    private let sessionRegistry = SessionRegistry()
    private let metrics = RelayMetrics()
    private var metricsTimer: Timer?
    private let pathMonitor = NWPathMonitor(requiredInterfaceType: .wifi)

    init() {
        pathMonitor.pathUpdateHandler = { [weak self] path in
            let ok = path.status == .satisfied
            Task { @MainActor [weak self] in
                self?.wifiConnected = ok
            }
        }
        pathMonitor.start(queue: DispatchQueue(label: "com.skybridge.relay.path"))

        // Publish throttled metrics twice per second so high-throughput transfers never flood MainActor.
        metricsTimer = Timer.scheduledTimer(withTimeInterval: 0.5, repeats: true) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.syncMetrics()
            }
        }
    }

    deinit {
        metricsTimer?.invalidate()
        pathMonitor.cancel()
        listener?.cancel()
    }

    func start() {
        stop()
        lastError = nil

        guard let nwPort = NWEndpoint.Port(rawValue: port) else {
            lastError = "Invalid port \(port)"
            return
        }

        runGeneration &+= 1
        let gen = runGeneration

        do {
            let params = NWParameters.tcp
            params.allowLocalEndpointReuse = true
            // Bind strictly to IPv4 loopback (127.0.0.1) so iOS usbmuxd connects cleanly
            // without triggering iOS Local Network Privacy prompts.
            params.requiredLocalEndpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: nwPort)

            let ln = try NWListener(using: params)
            ln.stateUpdateHandler = { [weak self] state in
                Task { @MainActor [weak self] in
                    guard let self, self.runGeneration == gen else { return }
                    switch state {
                    case .ready:
                        self.isRunning = true
                        if self.startedAt == nil {
                            self.startedAt = Date()
                        }
                        self.lastError = nil
                    case .failed(let err):
                        self.isRunning = false
                        self.startedAt = nil
                        self.lastError = err.localizedDescription
                        self.listener?.cancel()
                        self.listener = nil
                    case .cancelled:
                        self.isRunning = false
                        self.startedAt = nil
                    default:
                        break
                    }
                }
            }

            let registry = self.sessionRegistry
            let metrics = self.metrics
            ln.newConnectionHandler = { clientConn in
                metrics.connectionOpened()
                let sessionID = UUID()
                let sessionQueue = DispatchQueue(label: "com.skybridge.relay.session.\(sessionID.uuidString)", qos: .userInitiated)
                let session = ProxySession(
                    client: clientConn,
                    queue: sessionQueue,
                    onBytesFromMac: { n in metrics.addFromMac(n) },
                    onBytesToMac: { n in metrics.addToMac(n) },
                    onClose: {
                        registry.remove(sessionID)
                        metrics.connectionClosed()
                    }
                )
                registry.add(session, id: sessionID)
                session.start()
            }

            listener = ln
            isRunning = true
            startedAt = Date()
            ln.start(queue: listenerQueue)
        } catch {
            lastError = error.localizedDescription
            isRunning = false
            startedAt = nil
        }
    }

    func stop() {
        runGeneration &+= 1
        let oldListener = listener
        listener = nil
        isRunning = false
        startedAt = nil
        activeConnections = 0
        metrics.resetActive()

        let registry = sessionRegistry
        cleanupQueue.async {
            oldListener?.stateUpdateHandler = nil
            oldListener?.newConnectionHandler = nil
            oldListener?.cancel()
            registry.closeAll()
        }
    }

    func setPort(_ newPort: UInt16) {
        let wasRunning = isRunning
        port = newPort
        if wasRunning {
            start()
        }
    }

    func resetCounters() {
        metrics.resetAll()
        syncMetrics()
    }

    private func syncMetrics() {
        let snap = metrics.snapshot()
        if activeConnections != snap.active { activeConnections = snap.active }
        if totalConnections != snap.total { totalConnections = snap.total }
        if bytesToMac != snap.toMac { bytesToMac = snap.toMac }
        if bytesFromMac != snap.fromMac { bytesFromMac = snap.fromMac }
    }
}

// MARK: - Lock-Protected Throttled Metrics

private final class RelayMetrics: @unchecked Sendable {
    private let lock = NSLock()
    private var active: Int = 0
    private var total: UInt64 = 0
    private var toMac: UInt64 = 0
    private var fromMac: UInt64 = 0

    func connectionOpened() {
        lock.lock()
        active += 1
        total += 1
        lock.unlock()
    }

    func connectionClosed() {
        lock.lock()
        active = max(0, active - 1)
        lock.unlock()
    }

    func addToMac(_ n: Int) {
        guard n > 0 else { return }
        lock.lock()
        toMac += UInt64(n)
        lock.unlock()
    }

    func addFromMac(_ n: Int) {
        guard n > 0 else { return }
        lock.lock()
        fromMac += UInt64(n)
        lock.unlock()
    }

    func resetActive() {
        lock.lock()
        active = 0
        lock.unlock()
    }

    func resetAll() {
        lock.lock()
        total = 0
        toMac = 0
        fromMac = 0
        lock.unlock()
    }

    func snapshot() -> (active: Int, total: UInt64, toMac: UInt64, fromMac: UInt64) {
        lock.lock()
        defer { lock.unlock() }
        return (active, total, toMac, fromMac)
    }
}

// MARK: - Active Session Registry (keeps ProxySession alive until closed)

private final class SessionRegistry: @unchecked Sendable {
    private let lock = NSLock()
    private var sessions: [UUID: ProxySession] = [:]

    func add(_ session: ProxySession, id: UUID) {
        lock.lock()
        sessions[id] = session
        lock.unlock()
    }

    func remove(_ id: UUID) {
        lock.lock()
        sessions.removeValue(forKey: id)
        lock.unlock()
    }

    func closeAll() {
        lock.lock()
        let all = Array(sessions.values)
        sessions.removeAll()
        lock.unlock()
        for s in all {
            s.forceClose()
        }
    }
}

// MARK: - Per-Connection Dual HTTP/HTTPS CONNECT + SOCKS5 Session

private final class ProxySession: @unchecked Sendable {
    private let client: NWConnection
    private var upstream: NWConnection?
    private let queue: DispatchQueue
    private let onBytesFromMac: @Sendable (Int) -> Void
    private let onBytesToMac: @Sendable (Int) -> Void
    private let onClose: @Sendable () -> Void

    private let lock = NSLock()
    private var closed = false
    private var connectFinished = false
    private var buffer = Data()

    init(
        client: NWConnection,
        queue: DispatchQueue,
        onBytesFromMac: @escaping @Sendable (Int) -> Void,
        onBytesToMac: @escaping @Sendable (Int) -> Void,
        onClose: @escaping @Sendable () -> Void
    ) {
        self.client = client
        self.queue = queue
        self.onBytesFromMac = onBytesFromMac
        self.onBytesToMac = onBytesToMac
        self.onClose = onClose
    }

    func start() {
        client.stateUpdateHandler = { [weak self] state in
            switch state {
            case .ready:
                self?.readInitialHandshake()
            case .failed, .cancelled:
                self?.close()
            default:
                break
            }
        }
        client.start(queue: queue)
    }

    private func readInitialHandshake() {
        client.receive(minimumIncompleteLength: 1, maximumLength: 16384) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            if error != nil {
                self.close()
                return
            }
            guard let data, !data.isEmpty else {
                if isComplete { self.close() }
                return
            }
            self.buffer.append(data)
            guard let first = self.buffer.first else {
                self.close()
                return
            }

            if first == 0x05 {
                self.handleSOCKS5Greeting()
            } else {
                self.handleHTTPHeader()
            }
        }
    }

    // MARK: SOCKS5 (RFC 1928)

    private func handleSOCKS5Greeting() {
        guard buffer.count >= 2 else {
            readMore { [weak self] in self?.handleSOCKS5Greeting() }
            return
        }
        let nMethods = Int(buffer[1])
        guard buffer.count >= 2 + nMethods else {
            readMore { [weak self] in self?.handleSOCKS5Greeting() }
            return
        }
        buffer.removeFirst(2 + nMethods)
        buffer = Data(buffer) // Rebase startIndex to 0 after slicing Data.

        client.send(content: Data([0x05, 0x00]), completion: .contentProcessed { [weak self] err in
            if err != nil {
                self?.close()
                return
            }
            self?.handleSOCKS5Request()
        })
    }

    private func handleSOCKS5Request() {
        guard buffer.count >= 4 else {
            readMore { [weak self] in self?.handleSOCKS5Request() }
            return
        }
        let ver = buffer[0]
        let cmd = buffer[1]
        let atyp = buffer[3]
        guard ver == 0x05, cmd == 0x01 else {
            sendSOCKS5ReplyAndClose(code: 0x07)
            return
        }

        let host: String
        let portOffset: Int

        switch atyp {
        case 0x01: // IPv4
            guard buffer.count >= 10 else {
                readMore { [weak self] in self?.handleSOCKS5Request() }
                return
            }
            host = "\(buffer[4]).\(buffer[5]).\(buffer[6]).\(buffer[7])"
            portOffset = 8
        case 0x03: // Domain
            guard buffer.count >= 5 else {
                readMore { [weak self] in self?.handleSOCKS5Request() }
                return
            }
            let len = Int(buffer[4])
            guard buffer.count >= 5 + len + 2 else {
                readMore { [weak self] in self?.handleSOCKS5Request() }
                return
            }
            let domainData = buffer.subdata(in: 5..<(5 + len))
            guard let d = String(data: domainData, encoding: .utf8) else {
                sendSOCKS5ReplyAndClose(code: 0x01)
                return
            }
            host = d
            portOffset = 5 + len
        case 0x04: // IPv6
            guard buffer.count >= 22 else {
                readMore { [weak self] in self?.handleSOCKS5Request() }
                return
            }
            var parts: [String] = []
            for i in stride(from: 4, to: 20, by: 2) {
                let word = (UInt16(buffer[i]) << 8) | UInt16(buffer[i + 1])
                parts.append(String(format: "%x", word))
            }
            host = parts.joined(separator: ":")
            portOffset = 20
        default:
            sendSOCKS5ReplyAndClose(code: 0x08)
            return
        }

        let portVal = (UInt16(buffer[portOffset]) << 8) | UInt16(buffer[portOffset + 1])
        buffer.removeFirst(portOffset + 2)
        let trailing = Data(buffer)
        buffer.removeAll(keepingCapacity: false)

        connectUpstream(host: host, port: portVal, initialPayload: trailing) { [weak self] ok in
            guard let self else { return }
            if !ok {
                self.sendSOCKS5ReplyAndClose(code: 0x05)
                return
            }
            let reply = Data([0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0])
            self.client.send(content: reply, completion: .contentProcessed { [weak self] err in
                if err != nil {
                    self?.close()
                    return
                }
                self?.startBidirectionalPump()
            })
        }
    }

    private func sendSOCKS5ReplyAndClose(code: UInt8) {
        let reply = Data([0x05, code, 0x00, 0x01, 0, 0, 0, 0, 0, 0])
        client.send(content: reply, completion: .contentProcessed { [weak self] _ in
            self?.close()
        })
    }

    // MARK: HTTP & HTTPS CONNECT

    private func handleHTTPHeader() {
        let separator = Data("\r\n\r\n".utf8)
        guard let range = buffer.range(of: separator) else {
            if buffer.count > 65536 {
                close()
                return
            }
            readMore { [weak self] in self?.handleHTTPHeader() }
            return
        }

        let headerData = buffer.subdata(in: 0..<range.lowerBound)
        let remainder = buffer.subdata(in: range.upperBound..<buffer.count)
        buffer.removeAll(keepingCapacity: false)

        guard let headerText = String(data: headerData, encoding: .utf8) else {
            close()
            return
        }
        let lines = headerText.components(separatedBy: "\r\n")
        guard let requestLine = lines.first else {
            close()
            return
        }
        let parts = requestLine.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: true)
        guard parts.count >= 2 else {
            close()
            return
        }
        let method = String(parts[0]).uppercased()
        let target = String(parts[1])
        let version = parts.count >= 3 ? String(parts[2]) : "HTTP/1.1"

        if method == "CONNECT" {
            let (host, port) = parseHostPort(target, defaultPort: 443)
            guard !host.isEmpty else {
                close()
                return
            }
            connectUpstream(host: host, port: port, initialPayload: remainder) { [weak self] ok in
                guard let self else { return }
                if !ok {
                    let fail = Data("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n".utf8)
                    self.client.send(content: fail, completion: .contentProcessed { [weak self] _ in self?.close() })
                    return
                }
                let okResp = Data("HTTP/1.1 200 Connection Established\r\n\r\n".utf8)
                self.client.send(content: okResp, completion: .contentProcessed { [weak self] err in
                    if err != nil {
                        self?.close()
                        return
                    }
                    self?.startBidirectionalPump()
                })
            }
        } else {
            guard let url = URL(string: target), let host = url.host else {
                close()
                return
            }
            let port = UInt16(url.port ?? (url.scheme?.lowercased() == "https" ? 443 : 80))
            var path = url.path.isEmpty ? "/" : url.path
            if let q = url.query { path += "?\(q)" }

            var rebuilt = "\(method) \(path) \(version)\r\n"
            for line in lines.dropFirst() {
                if line.lowercased().hasPrefix("proxy-connection:") { continue }
                rebuilt += "\(line)\r\n"
            }
            rebuilt += "\r\n"
            var payload = Data(rebuilt.utf8)
            payload.append(remainder)

            connectUpstream(host: host, port: port, initialPayload: payload) { [weak self] ok in
                guard let self else { return }
                if !ok {
                    let fail = Data("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n".utf8)
                    self.client.send(content: fail, completion: .contentProcessed { [weak self] _ in self?.close() })
                    return
                }
                self.startBidirectionalPump()
            }
        }
    }

    private func parseHostPort(_ raw: String, defaultPort: UInt16) -> (String, UInt16) {
        if raw.hasPrefix("["), let end = raw.firstIndex(of: "]") {
            let host = String(raw[raw.index(after: raw.startIndex)..<end])
            let rest = raw[raw.index(after: end)...]
            if rest.hasPrefix(":"), let p = UInt16(rest.dropFirst()) {
                return (host, p)
            }
            return (host, defaultPort)
        }
        if let colon = raw.lastIndex(of: ":"), let p = UInt16(raw[raw.index(after: colon)...]) {
            return (String(raw[..<colon]), p)
        }
        return (raw, defaultPort)
    }

    // MARK: Upstream Connection & Streaming

    private func connectUpstream(
        host: String,
        port: UInt16,
        initialPayload: Data,
        completion: @escaping @Sendable (Bool) -> Void
    ) {
        guard let nwPort = NWEndpoint.Port(rawValue: port) else {
            completion(false)
            return
        }
        let params = NWParameters.tcp
        let remote = NWConnection(host: NWEndpoint.Host(host), port: nwPort, using: params)
        self.upstream = remote

        let finishOnce: @Sendable (Bool) -> Void = { [weak self] ok in
            guard let self else { return }
            self.lock.lock()
            let already = self.connectFinished
            self.connectFinished = true
            self.lock.unlock()
            if !already {
                completion(ok)
            }
        }

        remote.stateUpdateHandler = { [weak self] state in
            switch state {
            case .ready:
                if !initialPayload.isEmpty {
                    self?.onBytesFromMac(initialPayload.count)
                    remote.send(content: initialPayload, completion: .contentProcessed { err in
                        finishOnce(err == nil)
                    })
                } else {
                    finishOnce(true)
                }
            case .failed, .cancelled:
                finishOnce(false)
                self?.close()
            default:
                break
            }
        }
        remote.start(queue: queue)
    }

    private func startBidirectionalPump() {
        guard let upstream else {
            close()
            return
        }
        pump(from: client, to: upstream, onBytes: onBytesFromMac)
        pump(from: upstream, to: client, onBytes: onBytesToMac)
    }

    private func pump(from src: NWConnection, to dst: NWConnection, onBytes: @escaping @Sendable (Int) -> Void) {
        src.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            if let data, !data.isEmpty {
                onBytes(data.count)
                dst.send(content: data, completion: .contentProcessed { [weak self] sendErr in
                    if sendErr != nil {
                        self?.close()
                        return
                    }
                    if isComplete {
                        dst.send(content: nil, isComplete: true, completion: .contentProcessed { [weak self] _ in
                            self?.close()
                        })
                    } else {
                        self?.pump(from: src, to: dst, onBytes: onBytes)
                    }
                })
                return
            }
            if isComplete || error != nil {
                self.close()
            } else {
                self.pump(from: src, to: dst, onBytes: onBytes)
            }
        }
    }

    private func readMore(_ next: @escaping @Sendable () -> Void) {
        client.receive(minimumIncompleteLength: 1, maximumLength: 16384) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            if error != nil || (data?.isEmpty ?? true && isComplete) {
                self.close()
                return
            }
            if let data {
                self.buffer.append(data)
            }
            next()
        }
    }

    func forceClose() {
        close()
    }

    private func close() {
        lock.lock()
        if closed {
            lock.unlock()
            return
        }
        closed = true
        let up = upstream
        upstream = nil
        lock.unlock()

        client.stateUpdateHandler = nil
        up?.stateUpdateHandler = nil
        client.cancel()
        up?.cancel()
        onClose()
    }
}
