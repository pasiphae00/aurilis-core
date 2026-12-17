import AurilisKit
import Foundation
import UserNotifications

/// One line in the panel's conversation.
struct Line: Identifiable {
    enum Who { case owner, assistant, daemon }
    var id: Int
    var who: Who
    var text: String
}

/// The app's state: one connection to the daemon, and what it last said.
///
/// The socket client blocks, so every command runs on `work` and the result hops back to
/// the main actor. Commands queue behind each other, which is what the daemon does with
/// them anyway: it runs one turn at a time.
@MainActor
final class Model: ObservableObject {
    @Published var status: Status?
    @Published var approvals: [Approval] = []
    /// The conversation as the daemon keeps it: what was said on any surface, not only here.
    @Published var lines: [Line] = []
    /// The last thing that went wrong here, until the next message is sent.
    @Published var problem: String?
    @Published var draft = ""
    @Published var busy = false
    /// Why there is no connection, in words the owner can act on; nil while connected.
    @Published var offline: String? = "Connecting…"
    @Published var name = "Aurilis"

    private let path = defaultSocketPath()
    private let work = DispatchQueue(label: "aurilis.control")
    private var client: ControlClient?
    private var timer: Timer?

    /// Notifications need the app to be installed as a bundle; run from the build
    /// folder it has no identity to post them under.
    private let canNotify = Bundle.main.bundleIdentifier != nil

    init() {
        if canNotify {
            UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
        }
        connect()
        // The daemon says when something changes (`watch`). The timer is for reconnecting,
        // and a slow re-read in case a change was missed.
        timer = Timer.scheduledTimer(withTimeInterval: 10, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.tick() }
        }
    }

    private func tick() {
        if client == nil { connect() } else { refresh() }
    }

    private func connect() {
        let path = self.path
        work.async { [weak self] in
            do {
                let c = try ControlClient(path: path)
                c.onMessage = { [weak self] m in Task { @MainActor in self?.heard(m) } }
                c.onClose = { [weak self] in Task { @MainActor in self?.dropped() } }
                c.onChange = { [weak self] what in Task { @MainActor in self?.changed(what) } }
                try c.send(.listen)
                try c.send(.watch)
                Task { @MainActor in
                    guard let self else { return }
                    self.client = c
                    self.offline = nil
                    self.name = c.hello.name
                    self.refresh()
                    self.reload()
                }
            } catch {
                Task { @MainActor in self?.offline = error.localizedDescription }
            }
        }
    }

    private func dropped() {
        client = nil
        status = nil
        approvals = []
        offline = "The daemon went away. Trying again every few seconds."
    }

    /// Something the daemon said unprompted. It is in the transcript, so that is read again.
    private func heard(_ m: Message) {
        notify(m)
        reload()
        refresh()
    }

    /// Shows what the daemon said as a system notification. An urgent one breaks through
    /// a Focus where the system allows it, and makes a sound; each repeat is a new one.
    private func notify(_ m: Message) {
        guard canNotify else { return }
        let content = UNMutableNotificationContent()
        content.title = name
        content.body = m.text
        if m.level == "urgent" {
            content.interruptionLevel = .timeSensitive
            content.sound = .default
        }
        let id = "aurilis-\(m.id)-\(m.repeat ?? 0)"
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: content, trigger: nil))
    }

    /// The daemon named something that changed; it is asked for again.
    private func changed(_ what: String) {
        if what == "transcript" { reload() } else { refresh() }
    }

    /// Reads the conversation again. A line that asks for an approval is left out: the
    /// panel shows what is waiting, with its buttons.
    func reload() {
        run({ c -> [AurilisKit.Line] in try c.send(.history(max: 60)) }) { [weak self] said in
            guard let self else { return }
            self.lines = said.filter { $0.about != "approval" }.enumerated().map { i, l in
                Line(id: i, who: l.who == "owner" ? .owner : l.who == "assistant" ? .assistant : .daemon, text: l.text)
            }
        }
    }

    /// Runs a command off the main thread and delivers its result, or the error as a line.
    private func run<T: Sendable>(_ body: @escaping @Sendable (ControlClient) throws -> T, then: @escaping @MainActor (T) -> Void) {
        guard let client else { return }
        work.async { [weak self] in
            do {
                let value = try body(client)
                Task { @MainActor in then(value) }
            } catch {
                Task { @MainActor in
                    self?.busy = false
                    self?.problem = error.localizedDescription
                }
            }
        }
    }

    func refresh() {
        run({ c -> (Status, [Approval]) in (try c.send(.status), try c.send(.approvals)) }) { [weak self] s, a in
            self?.status = s
            self?.approvals = a
        }
    }

    func send() {
        let text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !busy, client != nil else { return }
        draft = ""
        busy = true
        problem = nil
        // Shown at once; the transcript, read again when the turn is done, has it for good.
        lines.append(Line(id: lines.count, who: .owner, text: text))
        run({ c -> TextReply in try c.send(.say(text)) }) { [weak self] _ in
            self?.busy = false
            self?.reload()
            self?.refresh()
        }
    }

    /// Approves or declines a whole batch. Only offered when the daemon shows this socket
    /// the code; otherwise the owner answers on the device that was shown it.
    func answer(_ code: String, approve: Bool) {
        busy = true
        problem = nil
        run({ c -> TextReply in try c.send(approve ? .approve(code) : .deny(code)) }) { [weak self] _ in
            self?.busy = false
            self?.reload()
            self?.refresh()
        }
    }
}
