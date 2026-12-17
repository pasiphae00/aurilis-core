import Foundation

/// What can go wrong talking to the daemon, said so the owner knows what to do.
public enum ControlError: Error, LocalizedError, Equatable {
    case notRunning(String)
    case refused(String)
    case version(daemon: Int)
    case daemon(String)
    case closed

    public var errorDescription: String? {
        switch self {
        case .notRunning(let path): return "Nothing is listening on \(path). Is aurilisd running?"
        case .refused(let path): return "Permission denied on \(path). The daemon runs as another user; add your uid to [control] allow_uids."
        case .version(let daemon): return "The daemon speaks control protocol \(daemon) and this app speaks \(controlProtocol). Update whichever is older."
        case .daemon(let message): return message
        case .closed: return "The daemon closed the connection."
        }
    }
}

/// A connection to the daemon's control socket.
///
/// One thread reads the socket for the life of the connection, so what the daemon says
/// unprompted arrives as it is said. Commands are sent one at a time; `send` blocks until
/// the answer comes, so call it off the main thread.
public final class ControlClient: @unchecked Sendable {
    public let hello: Hello
    /// Called on the reader thread for each unprompted message, once `.listen` is sent.
    public var onMessage: (@Sendable (Message) -> Void)?
    /// Called on the reader thread with the name of what changed ("transcript",
    /// "approvals", "records", "status"), once `.watch` is sent.
    public var onChange: (@Sendable (String) -> Void)?
    /// Called once, on the reader thread, when the connection ends.
    public var onClose: (@Sendable () -> Void)?

    private let fd: Int32
    private let sendLock = NSLock()
    private let state = NSCondition()
    private var pending: Reply?
    private var closed = false
    private var buffer = Data()

    /// Connects to the socket at `path` and reads the daemon's hello.
    public init(path: String) throws {
        // A local, because a closure can't read self.fd until every member is set.
        let sock = socket(AF_UNIX, SOCK_STREAM, 0)
        fd = sock
        guard sock >= 0 else { throw ControlError.notRunning(path) }
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(path.utf8)
        let capacity = MemoryLayout.size(ofValue: addr.sun_path)
        guard bytes.count < capacity else {
            close(sock)
            throw ControlError.notRunning(path)
        }
        withUnsafeMutableBytes(of: &addr.sun_path) { $0.copyBytes(from: bytes) }
        let ok = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(sock, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        guard ok == 0 else {
            let reason = errno
            close(sock)
            throw reason == EACCES || reason == EPERM ? ControlError.refused(path) : ControlError.notRunning(path)
        }
        // The daemon closes a connection from a user it doesn't serve without a word.
        var early = Data() // self.buffer can't be touched until every member is set
        guard let line = Self.readLine(sock, &early),
              let reply = try? controlDecoder().decode(Reply.self, from: line),
              let data = reply.data,
              let hello = try? controlDecoder().decode(Hello.self, from: data.raw)
        else {
            close(sock)
            throw ControlError.refused(path)
        }
        guard hello.protocol == controlProtocol else {
            close(sock)
            throw ControlError.version(daemon: hello.protocol)
        }
        self.hello = hello
        buffer = early
        let reader = Thread { [weak self] in self?.readLoop() }
        reader.name = "aurilis-control"
        reader.start()
    }

    deinit { shutdown(fd, SHUT_RDWR); close(fd) }

    /// Ends the connection.
    public func disconnect() { shutdown(fd, SHUT_RDWR) }

    /// Sends one command and returns its decoded answer.
    public func send<T: Decodable>(_ request: Request, as: T.Type = T.self) throws -> T {
        let reply = try roundTrip(request)
        guard let data = reply.data else { throw ControlError.closed }
        return try controlDecoder().decode(T.self, from: data.raw)
    }

    /// Sends one command whose answer doesn't matter beyond success.
    public func send(_ request: Request) throws { _ = try roundTrip(request) }

    private func roundTrip(_ request: Request) throws -> Reply {
        sendLock.lock()
        defer { sendLock.unlock() }
        var line = try JSONEncoder().encode(request)
        line.append(0x0A)
        let wrote = line.withUnsafeBytes { write(fd, $0.baseAddress, $0.count) }
        guard wrote == line.count else { throw ControlError.closed }
        state.lock()
        defer { state.unlock() }
        while pending == nil && !closed { state.wait() }
        guard let reply = pending else { throw ControlError.closed }
        pending = nil
        if reply.type == "error" { throw ControlError.daemon(reply.error ?? "the daemon reported an error") }
        return reply
    }

    private func readLoop() {
        while let line = Self.readLine(fd, &buffer) {
            guard let reply = try? controlDecoder().decode(Reply.self, from: line) else { continue }
            if reply.type == "change" {
                if let c = reply.change { onChange?(c) }
                continue
            }
            if reply.type == "message" {
                if let m = reply.message { onMessage?(m) }
                continue
            }
            state.lock()
            pending = reply
            state.signal()
            state.unlock()
        }
        state.lock()
        closed = true
        state.broadcast()
        state.unlock()
        onClose?()
    }

    /// The next line from the socket, without its newline; nil when the connection ends.
    private static func readLine(_ fd: Int32, _ buffer: inout Data) -> Data? {
        while true {
            if let nl = buffer.firstIndex(of: 0x0A) {
                let line = buffer.subdata(in: buffer.startIndex..<nl)
                buffer.removeSubrange(buffer.startIndex...nl)
                return line
            }
            var chunk = [UInt8](repeating: 0, count: 16 * 1024)
            let n = read(fd, &chunk, chunk.count)
            if n <= 0 { return nil }
            buffer.append(contentsOf: chunk[0..<n])
        }
    }
}

/// Where the daemon's socket is: `AURILIS_SOCKET`, else control.sock under `AURILIS_HOME`,
/// else ~/.aurilis/control.sock.
public func defaultSocketPath(environment: [String: String] = ProcessInfo.processInfo.environment) -> String {
    if let s = environment["AURILIS_SOCKET"], !s.isEmpty { return s }
    if let h = environment["AURILIS_HOME"], !h.isEmpty { return h + "/control.sock" }
    return NSHomeDirectory() + "/.aurilis/control.sock"
}
