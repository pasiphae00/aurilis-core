import Foundation

// The daemon's control protocol (RFC 0007), as the Go side defines it in
// internal/control/protocol.go. One JSON object per line each way. Keep the two in step:
// `kitcheck` decodes lines captured from the Go encoder.

/// The protocol version this client speaks.
public let controlProtocol = 1

/// One line to the daemon.
public struct Request: Encodable {
    public var cmd: String
    public var text: String?
    public var code: String?
    public var pick: String?
    public var mode: String?
    public var hours: Double?
    public var name: String?
    public var max: Int?
    public var id: Int?
    public var action: String?

    public init(cmd: String, text: String? = nil, code: String? = nil, pick: String? = nil, mode: String? = nil, hours: Double? = nil, name: String? = nil, max: Int? = nil, id: Int? = nil, action: String? = nil) {
        self.action = action
        self.cmd = cmd
        self.text = text
        self.code = code
        self.pick = pick
        self.mode = mode
        self.hours = hours
        self.name = name
        self.max = max
        self.id = id
    }

    public static func say(_ text: String) -> Request { Request(cmd: "say", text: text) }
    public static let status = Request(cmd: "status")
    public static let approvals = Request(cmd: "approvals")
    public static let checks = Request(cmd: "checks")
    /// The saved credentials, by name. Saving one is the command line's job: a value is
    /// typed at a terminal that doesn't show it.
    public static let secrets = Request(cmd: "secrets")
    public static let listen = Request(cmd: "listen")
    /// Starts the feed of what has changed; see `ControlClient.onChange`.
    public static let watch = Request(cmd: "watch")
    /// One of a record's own actions, as `Record.actions` lists them.
    public static func actRecord(_ kind: String, id: Int, action: String) -> Request { Request(cmd: "record_act", name: kind, id: id, action: action) }
    /// The last `max` things the owner was shown on any surface, oldest first.
    public static func history(max: Int) -> Request { Request(cmd: "history", max: max) }
    /// One kind of thing the assistant keeps, as `Status.records` lists them.
    public static func records(_ kind: String) -> Request { Request(cmd: "records", name: kind) }
    public static func addRecord(_ kind: String, text: String) -> Request { Request(cmd: "record_add", text: text, name: kind) }
    public static func deleteRecord(_ kind: String, id: Int) -> Request { Request(cmd: "record_delete", name: kind, id: id) }
    public static func approve(_ code: String, pick: String? = nil) -> Request { Request(cmd: "approve", code: code, pick: pick) }
    public static func deny(_ code: String) -> Request { Request(cmd: "deny", code: code) }
    public static func mode(_ name: String? = nil, hours: Double? = nil) -> Request { Request(cmd: "mode", mode: name, hours: hours) }
}

/// The first line of every connection.
public struct Hello: Decodable, Equatable {
    public var `protocol`: Int
    public var version: String
    public var name: String
    /// The owner's time zone, as an IANA name. Absent from an older daemon.
    public var timezone: String?
}

/// One thing said in the conversation, as the owner saw it.
public struct Line: Decodable, Equatable {
    public var at: Date
    public var who: String
    public var text: String
    /// "approval" on a line that asks for one, so a surface that shows open approvals
    /// with buttons can leave the line out. Absent otherwise.
    public var about: String?
}

/// One thing the assistant keeps: a note, a reminder.
public struct Record: Decodable, Equatable, Identifiable {
    public var id: Int
    public var text: String
    public var detail: String?
    /// What the owner can do to this one besides delete it: "pause", "resume". Absent
    /// when there is nothing.
    public var actions: [String]?
}

/// One kind of record, and what a surface may do with it besides list it.
public struct Kind: Decodable, Equatable {
    public var name: String
    /// A sentence saying what these are.
    public var about: String?
    public var add: Bool
    public var delete: Bool
}

/// The answer to record_add.
public struct Added: Decodable, Equatable {
    public var id: Int
}

/// The answer to say, approve, deny and mode.
public struct TextReply: Decodable {
    public var text: String
}

/// Something the daemon said unprompted: a reminder, a notice.
public struct Message: Decodable, Identifiable, Equatable {
    public var id: Int
    public var at: Date
    public var kind: String
    public var text: String
    /// "notify" or "urgent" (RFC 0016). An urgent message is sent again until the owner
    /// acknowledges it. Absent from an older daemon.
    public var level: String?
    /// How many times it was shown before this, for an urgent message sent again.
    public var `repeat`: Int?
}

/// One action waiting for the owner. `code` is absent when the daemon doesn't show codes
/// on the socket.
public struct Approval: Decodable, Identifiable, Equatable {
    public var code: String?
    public var batch: Int
    public var item: Int
    public var tool: String
    public var summary: String
    public var expires: String
    /// The same moment as an instant. Absent from an older daemon.
    public var expiresAt: Date?

    public var id: String { "\(batch).\(item)" }

    enum CodingKeys: String, CodingKey {
        case code, batch, item, tool, summary, expires
        case expiresAt = "expires_at"
    }
}

public struct JobState: Decodable, Equatable {
    public var name: String
    public var every: String
    public var lastRun: Date?
    public var lastError: String?
    public var runs: Int
    public var failures: Int

    enum CodingKeys: String, CodingKey {
        case name, every, runs, failures
        case lastRun = "last_run"
        case lastError = "last_error"
    }
}

public struct UsageTotal: Decodable, Equatable {
    public var model: String
    public var calls: Int
    public var input: Int
    public var output: Int
    public var cacheRead: Int
    public var cacheWrite: Int

    enum CodingKeys: String, CodingKey {
        case model, calls, input, output
        case cacheRead = "cache_read"
        case cacheWrite = "cache_write"
    }
}

/// A saved credential: never its value.
public struct Secret: Decodable, Equatable {
    public var name: String
    public var changed: Date
    public var usedBy: [String]

    enum CodingKeys: String, CodingKey {
        case name, changed
        case usedBy = "used_by"
    }
}

/// One program that adds tools to the assistant, and how it is doing.
public struct ExtensionState: Decodable, Equatable {
    public var name: String
    public var running: Bool
    public var tools: Int
    public var error: String?
    public var notes: [String]?
}

/// The daemon at a glance.
public struct Status: Decodable, Equatable {
    public var name: String
    public var version: String
    public var started: Date
    public var mode: String
    public var approvals: Int
    public var waiting: Int
    public var guards: [String]
    /// The modes the conversation can run in, and the kinds of record kept. Absent from
    /// an older daemon.
    public var modes: [String]?
    public var records: [String]?
    /// The same kinds, with what can be done to each. Absent from an older daemon.
    public var kinds: [Kind]?
    public var tools: Int
    public var jobs: [JobState]
    /// Absent when no extension is configured.
    public var extensions: [ExtensionState]?
    public var today: [UsageTotal]?
}

/// One recorded guard result.
public struct CheckResult: Decodable, Equatable {
    public var at: Date
    public var `guard`: String
    public var subject: String
    public var verdict: String
    public var reason: String
}

/// One line from the daemon, before its payload is decoded.
struct Reply: Decodable {
    var type: String
    var data: AnyJSON?
    var error: String?
    var message: Message?
    var change: String?
}

/// A JSON value kept as it arrived, to decode once its type is known.
struct AnyJSON: Decodable {
    let raw: Data
    init(from decoder: Decoder) throws {
        let value = try decoder.singleValueContainer().decode(JSONValue.self)
        raw = try JSONEncoder().encode(value)
    }
}

enum JSONValue: Codable {
    case null, bool(Bool), number(Double), string(String), array([JSONValue]), object([String: JSONValue])

    init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() { self = .null }
        else if let v = try? c.decode(Bool.self) { self = .bool(v) }
        else if let v = try? c.decode(Double.self) { self = .number(v) }
        else if let v = try? c.decode(String.self) { self = .string(v) }
        else if let v = try? c.decode([JSONValue].self) { self = .array(v) }
        else { self = .object(try c.decode([String: JSONValue].self)) }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .null: try c.encodeNil()
        case .bool(let v): try c.encode(v)
        case .number(let v): try c.encode(v)
        case .string(let v): try c.encode(v)
        case .array(let v): try c.encode(v)
        case .object(let v): try c.encode(v)
        }
    }
}

/// Go writes times as RFC 3339 with up to nine fractional digits; Foundation's ISO 8601
/// parser wants exactly none or three.
public func controlDecoder() -> JSONDecoder {
    let d = JSONDecoder()
    d.dateDecodingStrategy = .custom { decoder in
        let s = try decoder.singleValueContainer().decode(String.self)
        if let date = parseTime(s) { return date }
        throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "not an RFC 3339 time: \(s)"))
    }
    return d
}

func parseTime(_ s: String) -> Date? {
    var text = s
    // Drop the fraction, keeping it to add back: "2026-12-07T04:13:01.178819-05:00".
    var fraction = 0.0
    if let dot = text.firstIndex(of: ".") {
        let end = text[dot...].dropFirst().firstIndex { !$0.isNumber } ?? text.endIndex
        fraction = Double("0" + text[dot..<end]) ?? 0
        text.removeSubrange(dot..<end)
    }
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime]
    return f.date(from: text)?.addingTimeInterval(fraction)
}
