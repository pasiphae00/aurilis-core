import AurilisKit
import Foundation

/// One line in the panel's conversation.
struct Line: Identifiable {
    enum Who { case owner, assistant, daemon, problem }
    let id = UUID()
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
    @Published var lines: [Line] = []
    @Published var draft = ""
    @Published var busy = false
    /// Why there is no connection, in words the owner can act on; nil while connected.
    @Published var offline: String? = "Connecting…"
    @Published var name = "Aurilis"

    private let path = defaultSocketPath()
    private let work = DispatchQueue(label: "aurilis.control")
    private var client: ControlClient?
    private var timer: Timer?

    init() {
        connect()
        // Status and approvals change without the app being told (an approval lapses, a
        // job fails), so they are re-read on a slow timer; the same tick reconnects.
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
                try c.send(.listen)
                Task { @MainActor in
                    guard let self else { return }
                    self.client = c
                    self.offline = nil
                    self.name = c.hello.name
                    self.refresh()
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

    private func heard(_ m: Message) {
        lines.append(Line(who: .daemon, text: m.text))
        refresh()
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
                    self?.lines.append(Line(who: .problem, text: error.localizedDescription))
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
        lines.append(Line(who: .owner, text: text))
        run({ c -> TextReply in try c.send(.say(text)) }) { [weak self] reply in
            self?.busy = false
            self?.lines.append(Line(who: .assistant, text: reply.text))
            self?.refresh()
        }
    }

    /// Approves or declines a whole batch. Only offered when the daemon shows this socket
    /// the code; otherwise the owner answers on the device that was shown it.
    func answer(_ code: String, approve: Bool) {
        busy = true
        run({ c -> TextReply in try c.send(approve ? .approve(code) : .deny(code)) }) { [weak self] reply in
            self?.busy = false
            self?.lines.append(Line(who: .assistant, text: reply.text))
            self?.refresh()
        }
    }
}
