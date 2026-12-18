import AppKit
import AurilisKit
import SwiftUI

// The Aurilis menu-bar app: the daemon's status, what is waiting for approval, and the
// conversation, over the local control socket (RFC 0007). It holds no state of its own;
// quit it and nothing is lost.

enum Theme {
    static let secondary = Color.secondary
    static let warning = Color(red: 0.98, green: 0.70, blue: 0.10)
    static let critical = Color(red: 0.82, green: 0.23, blue: 0.23)
}

struct MenuLabel: View {
    @ObservedObject var model: Model

    var body: some View {
        // Status is shape plus a number, never colour alone.
        HStack(spacing: 3) {
            Image(systemName: model.offline != nil ? "moon.zzz" : model.approvals.isEmpty ? "moonphase.waxing.gibbous" : "exclamationmark.circle.fill")
                .accessibilityLabel(model.offline != nil ? "Not connected" : model.approvals.isEmpty ? "Connected" : "Approvals waiting")
            if !model.approvals.isEmpty { Text("\(Set(model.approvals.map(\.batch)).count)") }
        }
    }
}

struct PanelView: View {
    @ObservedObject var model: Model

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            header
            if let why = model.offline {
                Text(why).font(.callout).foregroundStyle(Theme.secondary).fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
            } else {
                Divider()
                // What is waiting scrolls in its own space, however long it is: all of
                // it can be read before it is approved, and the panel keeps its size.
                if !model.approvals.isEmpty { ScrollView { approvals }.frame(maxHeight: 230) }
                conversation
                composer
            }
            Divider()
            HStack {
                if let s = model.status, let u = s.today, !u.isEmpty {
                    Text("today: \(u.map(\.calls).reduce(0, +)) calls").font(.caption).foregroundStyle(Theme.secondary)
                }
                Spacer()
                Button("Quit") { NSApplication.shared.terminate(nil) }.buttonStyle(.link).font(.caption)
            }
        }
        .padding(14)
        // One size, always. A menu-bar panel that changes size after it opens comes
        // away from the menu bar.
        .frame(width: 380, height: 560)
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(model.name).font(.headline)
            if let s = model.status {
                Text("\(s.mode) · guards: \(s.guards.isEmpty ? "none" : s.guards.joined(separator: ", "))")
                    .font(.caption).foregroundStyle(Theme.secondary)
                ForEach(s.jobs.filter { $0.lastError != nil }, id: \.name) { j in
                    Label("job \(j.name) is failing: \(j.lastError ?? "")", systemImage: "exclamationmark.triangle.fill")
                        .font(.caption).foregroundStyle(Theme.warning)
                }
            }
        }
    }

    private var approvals: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Waiting for your OK").font(.subheadline.weight(.semibold))
            ForEach(batches, id: \.0) { batch, items in
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(items) { a in
                        VStack(alignment: .leading, spacing: 2) {
                            Text("\(a.item). \(a.tool)").font(.caption.weight(.semibold))
                            Text(a.summary).font(.caption.monospaced()).textSelection(.enabled)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    HStack {
                        Text("expires \(items[0].expires)").font(.caption2).foregroundStyle(Theme.secondary)
                        Spacer()
                        if let code = items[0].code {
                            Button("Decline") { model.answer(code, approve: false) }
                            Button("Approve") { model.answer(code, approve: true) }.keyboardShortcut(.defaultAction)
                        } else {
                            Text("answer on the device that has the code").font(.caption2).foregroundStyle(Theme.secondary)
                        }
                    }
                    .disabled(model.busy)
                }
                .padding(8)
                .background(RoundedRectangle(cornerRadius: 6).strokeBorder(Theme.warning.opacity(0.6)))
                .id(batch)
            }
        }
    }

    /// Approvals grouped by the batch one code answers.
    private var batches: [(Int, [Approval])] {
        Dictionary(grouping: model.approvals, by: \.batch).sorted { $0.key < $1.key }.map { ($0.key, $0.value.sorted { $0.item < $1.item }) }
    }

    private var conversation: some View {
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(model.lines) { line in
                        // The owner's own words sit in a box on the right, so a long
                        // message that wraps is still told apart from a reply.
                        Text(line.text)
                            .font(.callout)
                            .textSelection(.enabled)
                            .padding(line.who == .owner ? 6 : 0)
                            .background(RoundedRectangle(cornerRadius: 8).fill(line.who == .owner ? Color.primary.opacity(0.08) : Color.clear))
                            .padding(.leading, line.who == .owner ? 40 : 0)
                            .frame(maxWidth: .infinity, alignment: line.who == .owner ? .trailing : .leading)
                            .id(line.id)
                    }
                    if let problem = model.problem {
                        Label(problem, systemImage: "exclamationmark.triangle.fill")
                            .font(.callout).foregroundStyle(Theme.critical)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
            }
            .frame(minHeight: 120, maxHeight: .infinity)
            // The newest is what is shown: when the panel opens, and whenever what was
            // said changes, even if the number of lines kept doesn't.
            .defaultScrollAnchor(.bottom)
            .onChange(of: model.lines.map(\.text)) { _, _ in
                if let last = model.lines.last { proxy.scrollTo(last.id, anchor: .bottom) }
            }
            .onAppear {
                if let last = model.lines.last { proxy.scrollTo(last.id, anchor: .bottom) }
            }
        }
    }

    private var composer: some View {
        HStack {
            TextField(model.busy ? "Thinking…" : "Message \(model.name)", text: $model.draft)
                .textFieldStyle(.roundedBorder)
                .onSubmit { model.send() }
                .disabled(model.busy)
            if model.busy { ProgressView().controlSize(.small) }
        }
    }
}

struct AurilisDashApp: App {
    @StateObject private var model = Model()

    var body: some Scene {
        MenuBarExtra {
            PanelView(model: model)
        } label: {
            MenuLabel(model: model)
        }
        .menuBarExtraStyle(.window)
    }
}

AurilisDashApp.main()
