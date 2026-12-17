import AurilisKit
import Foundation

// Checks for AurilisKit, as a plain executable: `swift run kitcheck`.
// With a socket path it also talks to a running daemon: `swift run kitcheck ~/.aurilis/control.sock`.

var failures = 0
func check(_ ok: Bool, _ what: String) {
    if !ok {
        failures += 1
        print("FAIL: \(what)")
    }
}

// Lines exactly as the Go daemon writes them (internal/control), captured from a real run.
let status = #"{"name":"Aurilis","version":"0.1.0","started":"2026-12-07T04:13:01.178819-05:00","mode":"standard (claude-opus-5-5)","approvals":1,"waiting":0,"guards":["policy","facts"],"modes":["standard","smart"],"records":["notes","reminders"],"kinds":[{"name":"notes","add":true,"delete":true},{"name":"reminders","add":false,"delete":true}],"tools":8,"jobs":[{"name":"approvals","every":"30s","last_run":"2026-12-07T04:13:01.2-05:00","runs":1,"failures":0},{"name":"reminders","every":"20s","last_error":"disk full","runs":3,"failures":1}],"extensions":[{"name":"broken","running":false,"tools":0,"error":"extension broken: couldn't start: fork/exec /nonexistent/extension: no such file or directory"},{"name":"demo","running":true,"tools":8,"notes":["tool \"shapeless\" left out: tool demo_shapeless: the input schema must be a JSON Schema of type object"]}],"today":null}"#
let bare = #"{"name":"Aurilis","version":"0.1.0","started":"2026-12-07T04:13:01.178819-05:00","mode":"standard","approvals":0,"waiting":0,"guards":[],"tools":8,"jobs":[],"today":null}"#
let approvals = #"[{"code":"K7RA","batch":3,"item":1,"tool":"mail_send","summary":"To: bob@example.com\n\nhi\nAction 0123456789ab","expires":"2026-12-07 04:43 EST","expires_at":"2026-12-07T04:43:00.5-05:00"},{"batch":3,"item":2,"tool":"t","summary":"s","expires":"e"}]"#
let secrets = #"[{"name":"mail_password","changed":"2026-12-09T16:40:02.123456-05:00","used_by":["mail"]},{"name":"spare","changed":"2026-12-09T16:40:02-05:00","used_by":[]}]"#
let history = #"[{"at":"2026-12-09T16:17:58.538123-05:00","who":"owner","text":"hello"},{"at":"2026-12-09T16:17:59-05:00","who":"assistant","text":"Hi."},{"at":"2026-12-09T16:18:00-05:00","who":"daemon","text":"Needs your OK","about":"approval"}]"#
let records = #"[{"id":1,"text":"stand up","detail":"2026-12-10 09:00 EST","actions":["pause","switch_on"]},{"id":2,"text":"likes oat milk"}]"#
let hello = #"{"protocol":1,"version":"0.1.0","name":"Aurilis","timezone":"America/New_York"}"#
let message = #"{"id":7,"at":"2026-12-07T09:00:00Z","kind":"reminder","level":"urgent","text":"⏰ stand up","repeat":2}"#

do {
    let d = controlDecoder()
    let s = try d.decode(Status.self, from: Data(status.utf8))
    check(s.name == "Aurilis" && s.approvals == 1 && s.guards == ["policy", "facts"] && s.today == nil, "status fields")
    check(s.extensions?.count == 2 && s.extensions?[0].running == false && s.extensions?[0].error != nil && s.extensions?[1].tools == 8 && s.extensions?[1].notes?.count == 1, "extension states")
    check(try d.decode(Status.self, from: Data(bare.utf8)).extensions == nil, "a status with no extensions")
    check(s.jobs.count == 2 && s.jobs[1].lastError == "disk full" && s.jobs[0].lastRun != nil && s.jobs[1].lastRun == nil, "job states")
    // 04:13:01.178819 at -05:00 is 09:13:01.178819 UTC.
    check(abs(s.started.timeIntervalSince1970 - 1_796_634_781.178819) < 0.001, "a Go timestamp with microseconds: \(s.started.timeIntervalSince1970)")

    check(s.modes == ["standard", "smart"] && s.records == ["notes", "reminders"], "modes and record kinds")
    let lines = try d.decode([Line].self, from: Data(history.utf8))
    check(lines.count == 3 && lines[0].who == "owner" && lines[1].text == "Hi." && lines[1].about == nil && lines[2].about == "approval", "history")
    let recs = try d.decode([Record].self, from: Data(records.utf8))
    check(recs.count == 2 && recs[0].detail == "2026-12-10 09:00 EST" && recs[1].detail == nil, "records")
    check(recs[0].actions == ["pause", "switch_on"] && recs[1].actions == nil, "a record's actions")
    check(s.kinds?.count == 2 && s.kinds?[1].add == false && s.kinds?[1].delete == true, "what can be done to each kind")
    let act = String(data: try JSONEncoder().encode(Request.actRecord("instructions", id: 3, action: "pause")), encoding: .utf8) ?? ""
    check(act.contains(#""cmd":"record_act""#) && act.contains(#""action":"pause""#) && act.contains(#""id":3"#), "a record action: \(act)")
    check(try d.decode(Hello.self, from: Data(hello.utf8)).timezone == "America/New_York", "the greeting's time zone")
    let asked = String(data: try JSONEncoder().encode(Request.deleteRecord("notes", id: 2)), encoding: .utf8) ?? ""
    check(asked.contains(#""cmd":"record_delete""#) && asked.contains(#""name":"notes""#) && asked.contains(#""id":2"#), "a record request: \(asked)")

    let sec = try d.decode([Secret].self, from: Data(secrets.utf8))
    check(sec.count == 2 && sec[0].name == "mail_password" && sec[0].usedBy == ["mail"] && sec[1].usedBy.isEmpty, "saved credentials")

    let a = try d.decode([Approval].self, from: Data(approvals.utf8))
    check(a.count == 2 && a[0].code == "K7RA" && a[1].code == nil && a[0].id == "3.1", "approvals, with and without a code")
    check(a[0].expiresAt != nil && a[1].expiresAt == nil, "an approval's expiry as an instant")

    let m = try d.decode(Message.self, from: Data(message.utf8))
    check(m.id == 7 && m.text == "⏰ stand up" && m.level == "urgent" && m.repeat == 2, "a pushed message")

    let req = try JSONEncoder().encode(Request.approve("K7RA", pick: "only 1"))
    let obj = try JSONSerialization.jsonObject(with: req) as? [String: String]
    check(obj == ["cmd": "approve", "code": "K7RA", "pick": "only 1"], "a request carries only the fields that are set")

    check(defaultSocketPath(environment: ["AURILIS_HOME": "/x"]) == "/x/control.sock", "socket path from AURILIS_HOME")
    check(defaultSocketPath(environment: ["AURILIS_SOCKET": "/s", "AURILIS_HOME": "/x"]) == "/s", "AURILIS_SOCKET wins")
} catch {
    check(false, "decoding threw: \(error)")
}

do {
    _ = try ControlClient(path: "/nonexistent/control.sock")
    check(false, "connecting to nothing must fail")
} catch let e as ControlError {
    check(e == .notRunning("/nonexistent/control.sock"), "a missing socket is reported as not running")
} catch {
    check(false, "unexpected error: \(error)")
}

if CommandLine.arguments.count > 1 {
    do {
        let c = try ControlClient(path: CommandLine.arguments[1])
        let s: Status = try c.send(.status)
        let a: [Approval] = try c.send(.approvals)
        let mode: TextReply = try c.send(.mode())
        check(s.name == c.hello.name && s.version == c.hello.version, "status agrees with hello")
        do {
            try c.send(Request(cmd: "nonsense"))
            check(false, "an unknown command must be an error")
        } catch let e as ControlError {
            check(e == .daemon(#"unknown command "nonsense""#), "the daemon's error text comes through: \(e)")
        }
        print("live: \(c.hello.name) \(c.hello.version), \(s.tools) tools, \(a.count) approvals, mode \(mode.text.split(separator: "\n")[0])")
    } catch {
        check(false, "live check: \(error.localizedDescription)")
    }
}

print(failures == 0 ? "kitcheck: ok" : "kitcheck: \(failures) failed")
exit(failures == 0 ? 0 : 1)
