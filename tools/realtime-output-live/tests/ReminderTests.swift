import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

@main
@MainActor
struct ReminderTests {
    static let item = String(repeating: "a", count: 32)
    static let delivery = String(repeating: "b", count: 32)
    static let device = "dev_" + String(repeating: "c", count: 32)
    static let credential = String(repeating: "d", count: 43)
    static let base = "ws://127.0.0.1:18040/live"
    static var checks = 0
    static func check(_ value: Bool, _ reason: String) {
        checks += 1
        if !value { fatalError(reason) }
    }
    static func endpoint(_ url: String = "ws://127.0.0.1:18040/live") -> ReminderEndpoint? {
        ReminderEndpoint(url: URL(string: url)!, device: device, credential: credential)
    }
    static func row(_ status: String, _ token: String? = nil) -> String {
        let key = token.map { ",\"delivery_id\":\"\($0)\"" } ?? ""
        return #"{"id":"\#(item)","status":"\#(status)","due":"2026-12-15T11:00:00Z","zone":"Asia/Shanghai","recipient":"self","text":"合成提醒"\#(key)}"#
    }
    static func data(_ string: String) -> Data { Data(string.utf8) }

    static func checkRecovery() async {
        var status = "due"
        var fail = false, denied = false, blocked = true
        var action: (() async -> Void)?
        var starts = 0, proofs: [ReminderProof] = []
        var completion: ((Bool) -> Void)?
        let inbox = ReminderInbox(isCurrent: { true }, canSpeak: { true }, request: { op in
            if denied { throw ReminderError.unavailable }
            if fail { throw ReminderError.invalid }
            switch op {
            case .list:
                let trigger = action
                action = nil
                await trigger?()
                return data("{\"items\":[\(row(status))]}")
            case .claim: return data(row("claimed", delivery))
            case let .receipt(_, proof):
                proofs.append(proof)
                status = proof.rawValue
                return data("{\"status\":\"\(status)\"}")
            }
        }, speak: { _, done in
            if blocked { return false }
            starts += 1
            completion = done
            return true
        }, stop: {})
        var failures: [String] = []
        func expect(_ ok: Bool, _ why: String) {
            if !ok { failures.append(why) }
        }
        await inbox.poll()
        blocked = false
        await inbox.poll()
        expect(starts == 1 && proofs == [.received], "lost audio reservation")
        if starts == 0 {
            inbox.reset()
            status = "due"
            await inbox.poll()
        }
        completion?(true)
        await inbox.poll()
        expect(inbox.canConfirm(item), "missing initial confirmation")
        action = { await inbox.replay(item) }
        let old = starts
        await inbox.poll()
        expect(starts == old + 1, "click lost during polling")
        completion?(true)
        var updates = 0
        inbox.onChange = { updates += 1 }
        await inbox.poll()
        expect(updates == 1, "missing list render")
        action = { inbox.suspend() }
        await inbox.poll()
        expect(updates == 1, "late render after blur")
        expect(inbox.items.isEmpty && !inbox.canConfirm(item), "exposed on blur")
        await inbox.poll()
        expect(inbox.canConfirm(item), "lost proof after blur")
        fail = true
        await inbox.poll()
        expect(!inbox.canConfirm(item), "exposed when offline")
        fail = false
        await inbox.poll()
        expect(inbox.canConfirm(item), "lost proof after network error")
        action = { await inbox.confirm(item) }
        await inbox.poll()
        expect(proofs.last == .confirmed, "confirmation ignored")
        inbox.reset()
        status = "due"
        await inbox.poll()
        completion?(true)
        await inbox.poll()
        denied = true
        await inbox.poll()
        denied = false
        await inbox.poll()
        expect(!inbox.canConfirm(item), "authorization loss kept proof")
        check(failures.isEmpty, failures.joined(separator: ", "))
    }

    static func checkOffer() async throws {
        let api = endpoint()!
        let offerData = #"{"type":"ready","session_id":"\#(item)","reminders":true}"#
        let ready = try JSONSerialization.jsonObject(with: data(offerData)) as! [String: Any]
        func offer(_ event: [String:Any], _ kind: String = "mac_native", test: Bool = false) -> ReminderOffer? {
            ReminderOffer(event: event, endpoint: api, kind: kind, speakerTest: test)
        }
        for value in [false, 1, "true", NSNull()] as [Any] {
            var bad = ready
            bad["reminders"] = value
            check(offer(bad) == nil, "non-boolean or false flag")
        }
        check(offer(["type":"ready", "session_id":item]) == nil, "old backend")
        check(offer(["type":"ready", "session_id":"bad", "reminders":true]) == nil, "invalid session")
        check(offer(ready, "mac_fixture") == nil && offer(ready, test:true) == nil, "diagnostic mode")
        var active = true, denied = false, malformed = false
        let box = ReminderInbox(isCurrent: { active }, canSpeak: { false },
            request: { _ in
                if denied { throw ReminderError.unavailable }
                return data(malformed ? "{}" : #"{"items":[]}"#)
            }, speak: { _, _ in false }, stop: {})
        var pending = offer(ready)
        func take(_ endpoint: ReminderEndpoint = api, voice: Bool = true) -> [String:String]? {
            box.accept(&pending, endpoint: endpoint, hasVoice: voice)
        }
        check(take() == nil, "opt-in before authenticated list")
        malformed = true
        await box.poll()
        check(take() == nil, "invalid list")
        malformed = false
        await box.poll()
        active = false
        check(take() == nil, "inactive window")
        active = true
        check(take(voice:false) == nil, "no speech voice")
        let other = ReminderEndpoint(url:URL(string:base)!,device:device,credential:String(repeating:"x",count:43))!
        check(take(other) == nil, "credential changed")
        check(take() == ["type":"reminder_ready","session_id":item], "no scoped handshake")
        check(take() == nil, "duplicate handshake")
        func shows(_ accepted: ReminderEndpoint?, voice: Bool = true) -> Bool {
            box.canAdvertise(accepted, endpoint: api, hasVoice: voice)
        }
        check(shows(api), "healthy acknowledged session")
        check(!shows(nil) && !shows(other), "unacknowledged or stale endpoint")
        check(!shows(api,voice:false), "voice no longer available")
        active = false
        check(!shows(api), "hidden acknowledged session")
        active = true
        pending = offer(ready)
        box.suspend()
        check(take() == nil, "resumed without reauthentication")
        await box.poll()
        denied = true
        await box.poll()
        check(take() == nil, "revoked list")
        check(!shows(api), "stale hint after denial")
        denied = false
        await box.poll()
        check(shows(api), "missing hint after recovery")
        check(take() != nil, "new call after recovery")
    }

    static func main() async throws {
        try await checkOffer()
        for bad in ["ws://localhost:18040/live","ws://127.0.0.1:80/live",base+"?x=1",base+"#x", "ws://example.org:18040/live"] {
            check(endpoint(bad) == nil, "unsafe destination")
        }
        var mic = ReminderAudioGate()
        check(!mic.reserve(at: 0, voiceActive: true), "overlapping reply")
        check(!mic.suppress([1700, 3100], at: 1), "silenced live speech")
        check(!mic.reserve(at: 1.1, voiceActive: false), "talking over child")
        check(mic.reserve(at: 2, voiceActive: false), "failed to reserve quiet output")
        check(mic.suppress([4200], at: 2.1), "speech echoed back to provider")
        check(!mic.reserve(at: 3, voiceActive: false), "reentrant output")
        mic.release(at: 4)
        check(mic.suppress([1500], at: 4.1) && !mic.suppress([1500], at: 4.5), "tail or microphone resumption")
        let api = endpoint()!
        let request = try api.request(.receipt(delivery, .received))
        check(request.httpMethod == "POST" && request.url!.absoluteString == "http://127.0.0.1:18040/reminders/receipt", "wrong path")
        check(request.value(forHTTPHeaderField: "X-Session-ID") == nil && request.httpBody == nil, "microphone session required")
        check(request.value(forHTTPHeaderField: "X-Device-ID") == device && request.value(forHTTPHeaderField:"Authorization") == "Bearer "+credential, "missing auth")
        check(request.value(forHTTPHeaderField: "X-Reminder-Delivery") == delivery && request.value(forHTTPHeaderField:"X-Reminder-Receipt") == "received", "missing receipt")
        check((try? api.request(.receipt("bad", .played))) == nil,"bad token")

        var calls: [ReminderAction] = [], status = "due", foreground = true, quiet = true
        var completions: [(Bool) -> Void] = []
        var interrupted = 0, after: ((ReminderAction) -> Void)?
        var refused = false, failure = false, badClaim = false
        let box = ReminderInbox(isCurrent: { foreground }, canSpeak: { quiet },
            request: { action in
                calls.append(action)
                after?(action)
                if refused { throw ReminderError.unavailable }
                if failure { throw ReminderError.invalid }
                switch action {
                case .list: return data("{\"items\":[\(row(status))]}")
                case .claim: return data(row("claimed",badClaim ? "bad" : delivery))
                case .receipt(_,let proof):
                    status = proof.rawValue
                    return data("{\"status\":\"\(status)\"}")
                }
            }, speak: { text, done in
                check(text.contains("合成提醒"), "wrong content")
                completions.append(done)
                return true
            }, stop: { interrupted += 1 })
        quiet = false
        await box.poll()
        check(calls == [.list] && completions.isEmpty, "claimed during voice")
        quiet = true
        badClaim = true
        await box.poll()
        check(completions.isEmpty && !calls.contains(.receipt(delivery,.received)), "accepted malformed claim")
        badClaim = false
        calls = []
        await box.poll()
        check(calls == [.list,.claim,.receipt(delivery,.received)] && completions.count == 1, "receipt must precede sound")
        check(!box.canConfirm(item), "received is not played")
        await box.poll()
        check(!calls.contains(.receipt(delivery,.played)), "premature proof")
        completions[0](true)
        completions[0](true)
        await box.poll()
        check(calls.filter { $0 == .receipt(delivery,.played) }.count == 1, "missing or duplicate played")
        check(!calls.contains(.receipt(delivery,.confirmed)) && box.canConfirm(item), "implicit personal confirmation")
        await box.confirm(item)
        check(calls.last == .receipt(delivery,.confirmed) && !box.canConfirm(item), "explicit confirmation missing")
        status = "due"
        await box.poll()
        check(completions.count == 1, "duplicate delivery")
        status = "missed"
        await box.poll()
        check(box.items.first?.status == .missed && completions.count == 1, "automatic replay")
        calls = []
        await box.replay(item)
        check(completions.count == 2 && calls == [.list], "replay without re-authorization")
        completions[1](true)
        await box.poll()
        check(calls == [.list,.list], "manual playback rewrote missed delivery")
        refused = true
        await box.replay(item)
        check(box.items.isEmpty && completions.count == 2, "replayed after revoke")
        refused = false
        for cut in [ReminderAction.list,.claim,.receipt(delivery,.received)] {
            box.reset()
            foreground = true
            status = "due"
            after = { if $0 == cut { foreground = false } }
            calls = []
            await box.poll()
            check(calls.last == cut && box.items.isEmpty && completions.count == 2, "stale foreground result")
        }
        box.reset()
        foreground = true
        after = { if $0 == .receipt(delivery,.received) { quiet = false } }
        status = "due"
        await box.poll()
        check(completions.count == 2,"talking after pickup")
        quiet = true
        after = nil
        await box.poll()
        check(completions.count == 3,"did not resume when idle")
        calls = []
        refused = true
        await box.poll()
        check(interrupted > 0 && box.items.isEmpty, "revoked output survived")
        completions[2](true)
        refused = false
        status = "due"
        box.reset()
        await box.poll()
        check(completions.count == 4,"new activation")
        completions[2](true)
        completions[3](false)
        await box.poll()
        check(!calls.contains(.receipt(delivery,.played)), "cut or stale completion counted as playback")
        failure = true
        await box.poll()
        check(box.items.isEmpty,"stale content shown on failure")
        await checkRecovery()
        print("PASS \(checks) reminder checks")
    }
}
