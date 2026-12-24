// Linux only. Compile this extension in the same file as the private event handler.
// From tools/realtime-output-live in an isolated copy:
// sed 's/^import AVFoundation$/import FoundationNetworking/' LiveClient.swift >../../Session.swift
// cat tests/LiveStatusTests.swift >>../../Session.swift
// swiftc -parse-as-library -swift-version 5 ../../Session.swift SpeakerObservation.swift SpeakerGuide.swift Homework.swift Reminders.swift -o ../../status-check && ../../status-check
#if os(Linux)
@main
enum LiveStatusTests {
    static func main() throws { try LiveClient.checkNotes() }
}

extension LiveClient {
    static func checkNotes() throws {
        let url = URL(string: "ws://localhost")!
        var client = LiveClient(url: url, ownsIdentity: false)
        var notes: [String] = []
        client.status = { notes.append($0) }
        func event(_ type: String, _ id: Int = 0, code: String = "") throws {
            var payload: [String: Any] = ["type": type, "id": id, "sent": 2880, "code": code]
            if client.speakerTest {
                payload["session_id"] = String(repeating: "a", count: 32)
                if type == "ready" { payload["speaker_test"] = true; payload["speaker_enabled"] = true }
            }
            let data = try JSONSerialization.data(withJSONObject: payload)
            try client.message(.string(String(decoding: data, as: UTF8.self)))
        }
        func packet(_ id: UInt8) throws {
            try client.message(.data(Data([0, 0, 0, id, 1])))
        }
        var failures = 0
        func check(_ expected: String, line: Int = #line) {
            if notes.last?.contains(expected) != true {
                print("line \(line) expected \(expected), got \(notes.last ?? "nil")")
                failures += 1
            }
        }
        try event("ready")
        try event("status", code: "turn_failed")
        check("未完成")
        try event("status", code: "listening")
        check("正在听")
        try event("status", code: "thinking")
        let beforeBegin = notes.count
        try event("begin", 1)
        precondition(notes.count == beforeBegin)
        try packet(1)
        check("正在播放")
        try packet(1)
        try event("end", 1)
        client.audio?.onCompleted?(1440)
        check("正在播放")
        client.audio?.onCompleted?(2880)
        check(idleStatus)

        try event("begin", 2)
        try packet(2)
        try event("status", code: "thinking")
        check("正在想")
        try packet(2)
        try event("drain", 2)
        check("正在想")
        client.audio?.onCompleted?(2880)
        check("正在想")

        try event("begin", 3)
        try packet(3)
        check("正在播放")
        try packet(3)
        try event("drain", 3)
        check("尾音")
        try event("status", code: "turn_failed")
        client.audio?.onCompleted?(2880)
        check("未完成")
        try event("begin", 4)
        try event("status", code: "listening")
        try packet(4)
        check("正在听")
        try event("status", code: "input_too_long")
        check("分几句")
        try packet(4)
        try event("drain", 4)
        check("分几句")
        var result: [Bool] = []
        client.ended = { result.append($0) }
        let lateCompletion = client.audio?.onCompleted
        try event("status", code: "drain_failed")
        let closedOnTimeout = client.closed
        client.fail("连接已结束，可重新开始。")
        lateCompletion?(2880)
        check("未收到播放完成确认")
        guard closedOnTimeout && result == [false] && client.completed == 0 else {
            print("expected immediate close on missing playback receipt")
            exit(1)
        }

        // The server can seal the reply before our "played" reaches it.
        // It still needs "drained" on that boundary, not a second local finish.
        func receipts() throws -> [String] {
            try client.outgoing.map { frame in
                guard case .string(let text) = frame,
                      let body = try JSONSerialization.jsonObject(with: Data(text.utf8)) as? [String: Any],
                      body["type"] as? String == "receipt", body["id"] as? Int == 1,
                      body["accepted"] as? Int == 2880, body["completed"] as? Int == 2880,
                      body["basis"] as? String == "CoreAudio_dataPlayedBack",
                      let terminal = body["terminal"] as? String else { throw ClientFailure("unexpected_receipt") }
                return terminal
            }
        }
        for order in ["already played", "pending tail", "completed before end", "progress only"] {
            client = LiveClient(url: url, ownsIdentity: false)
            client.status = { notes.append($0) }
            try event("ready")
            let fixture = try RealtimeFixture(path: "", queue: client.queue)
            client.fixture = fixture
            try event("begin", 1)
            try packet(1)
            try packet(1)
            let audio = client.audio!
            let complete = audio.onCompleted!
            let progressOnly = order == "progress only"
            if order == "completed before end" || progressOnly { complete(2880) }
            if !progressOnly { try event("end", 1) }
            if order == "already played" { complete(2880) }
            let pending = order == "pending tail"
            let before = notes.count
            try event("drain", 1)
            if pending {
                let waitingNotes = notes.count
                try event("drain", 1)
                if notes.count != waitingNotes {
                    print("duplicate drain repeated tail notice")
                    failures += 1
                }
                let early = try receipts()
                if !early.isEmpty || !client.active || audio.ends != 0 {
                    print("drain credited the tail before completion")
                    failures += 1
                }
                complete(2880)
            }
            let interrupted = pending || progressOnly
            let expected = interrupted ? ["progress", "drained"] : ["progress", "played", "drained"]
            let sent = try receipts()
            if sent != expected || client.active || client.closed {
                print("missing or wrong boundary for \(order): \(sent)")
                failures += 1
            }
            if audio.ends != 1 || fixture.interruptions != (interrupted ? 1 : 0) ||
                fixture.completions != (interrupted ? 0 : 1) || (!interrupted && notes.count != before) {
                print("duplicate finish for \(order): ends \(audio.ends), interruptions \(fixture.interruptions)")
                failures += 1
            }
            for invalid in [#"{"type":"drain","id":2,"sent":2880}"#, #"{"type":"drain","id":1,"sent":1440}"#] {
                do {
                    try client.message(.string(invalid))
                    print("ignored mismatched drain for \(order)")
                    failures += 1
                } catch let error as ClientFailure where error.description == "drain_boundary" {}
            }
            let finishedEnds = audio.ends
            try event("drain", 1)
            let repeated = try receipts()
            if repeated != sent || audio.ends != finishedEnds {
                print("duplicate drain repeated effects for \(order)")
                failures += 1
            }
            let endsBeforeNext = audio.ends
            try event("begin", 2)
            try packet(2)
            complete(2880)
            if !client.active || client.completed != 0 || audio.ends != endsBeforeNext {
                print("old finish leaked into the next reply for \(order)")
                failures += 1
            }
        }

        client = LiveClient(url: url, ownsIdentity: false)
        try event("ready")
        do {
            try client.message(.string(#"{"type":"drain","id":0,"sent":0}"#))
            print("accepted drain before first reply")
            failures += 1
        } catch let error as ClientFailure where error.description == "drain_boundary" {}
        if !client.outgoing.isEmpty || client.audio?.ends != 0 {
            print("unbound drain sent a receipt or stopped playback")
            failures += 1
        }

        // A late drain from the previous reply must not release the guide
        // after the next question has already entered the thinking state.
        client = LiveClient(url: url, speakerTest: true)
        var guide = SpeakerGuide()
        guide.connect(generation: client.generation, enabled: true)
        client.speakerGuideEvent = { guide.handle($0, generation: $1) }
        try event("ready")
        try event("begin", 1)
        try packet(1)
        try packet(1)
        try event("end", 1)
        client.audio?.onCompleted?(2880)
        precondition(guide.canPrepare)
        try event("status", code: "thinking")
        precondition(!guide.canPrepare)
        try event("drain", 1)
        if guide.canPrepare {
            print("late drain released the guide during the next question")
            failures += 1
        }

        // A stopped engine can leave queued callbacks from this or an older reply.
        // Only the first buffer was confirmed while audio was running.
        for phase in ["stream", "end", "drain", "packet"] {
            client = LiveClient(url: url, ownsIdentity: false)
            client.status = { notes.append($0) }
            result.removeAll()
            client.ended = { result.append($0) }
            try event("ready")
            try event("begin", 1)
            try packet(1)
            let previous = client.audio!.onCompleted!
            previous(1440)
            try event("end", 1)
            try event("begin", 2)
            try packet(2)
            try packet(2)
            let audio = client.audio!
            let current = audio.onCompleted!
            current(1440)
            if phase == "end" || phase == "drain" { try event(phase, 2) }
            precondition(!client.closed && client.active && client.completed == 1440)
            // With no socket, every receipt stays queued until finish clears it.
            let sentBeforeStop = client.outgoing.count
            var sentAtFailure: Int?
            client.status = { [weak client] text in
                notes.append(text)
                sentAtFailure = client?.outgoing.count
            }
            audio.engine.isRunning = false
            previous(1440)
            if client.closed || !result.isEmpty {
                print("stale completion closed the new reply")
                failures += 1
            }
            if phase == "packet" {
                try packet(2)
            } else {
                current(2880)
            }
            let failedImmediately = client.closed && result == [false]
            current(2880)
            if !failedImmediately || result != [false] || client.completed != 1440 ||
                client.accepted != 2880 || audio.enqueued != 3 || audio.ends != 1 ||
                audio.stops != 1 || sentAtFailure != sentBeforeStop || notes.last?.contains("重新开始") != true {
                print("stopped engine \(phase): confirmed \(client.completed), queued \(audio.enqueued), ends \(audio.ends), stops \(audio.stops)")
                failures += 1
            }
        }

        // Advance only the serial queue's delayed work, never the audio callbacks.
        for phase in ["stream", "end", "drain", "partial"] {
            client = LiveClient(url: url, ownsIdentity: false)
            result.removeAll()
            client.ended = { result.append($0) }
            var beforeCleanup: Int?
            client.status = { [weak client] note in
                notes.append(note)
                beforeCleanup = client?.outgoing.count
            }
            try event("ready")
            try event("begin", 1)
            client.queue.advance(10)
            precondition(!client.closed, "no timeout before the first packet")
            try packet(1)
            let audio = client.audio!
            let done = audio.onCompleted!
            let partial = phase == "partial"
            client.queue.advance(2)
            try packet(1)
            if partial { done(1440) }
            if phase == "drain" || phase == "end" { try event(phase, 1) }
            client.queue.advance(1)
            done(partial ? 1440 : 0) // A gap or repeated count is not progress.
            if partial { client.queue.advance(2) }
            precondition(!client.closed, "deadline must move with confirmed progress")
            let count = client.outgoing.count
            client.queue.advance(1)
            let timedOut = client.closed && result == [false] && beforeCleanup == count
            done(2880)
            client.fail("连接已结束，可重新开始。")
            if !timedOut || client.completed != (partial ? 1440 : 0) || audio.ends != 0 ||
                audio.stops != 1 || result != [false] || notes.last?.contains("播放") != true ||
                notes.last?.contains("重新开始") != true {
                print("missing playback timeout or false credit for \(phase)")
                failures += 1
            }
        }

        client = LiveClient(url: url, ownsIdentity: false)
        try event("ready")
        try event("begin", 1)
        try packet(1)
        client.audio?.onCompleted?(1440)
        precondition(!client.queue.hasTimer, "stop the timeout when caught up")
        client.queue.advance(8)
        precondition(!client.closed, "do not time out while waiting for the server")
        try packet(1)
        client.queue.advance(4)
        if !client.closed || client.completed != 1440 {
            print("missing timeout after an empty queue")
            failures += 1
        }

        client = LiveClient(url: url, ownsIdentity: false)
        try event("ready")
        try event("begin", 1)
        try packet(1)
        client.audio?.onCompleted?(1440)
        try packet(1)
        client.queue.advance(2)
        try event("end", 1)
        client.audio?.onCompleted?(2880)
        try event("begin", 2)
        try packet(2)
        client.queue.advance(3)
        precondition(!client.closed, "old timer closed a later reply")
        client.queue.advance(1)
        if !client.closed { print("missing playback timeout on the next reply"); failures += 1 }

        client = LiveClient(url: url, ownsIdentity: false)
        try event("ready")
        try event("begin", 1)
        try packet(1)
        client.finish(true)
        if client.queue.hasTimer { print("stop left a playback timer"); failures += 1 }

        // Test the real status handler with synthetic microphone and reservation times.
        for code in ["listening", "thinking"] {
            for playing in [false, true] {
                client = LiveClient(url: url, ownsIdentity: false)
                try event("ready")
                var interrupted = 0
                client.interruptReminder = { interrupted += 1 }
                if playing { precondition(client.reserveReminder()) }
                let before = ProcessInfo.processInfo.systemUptime
                try event("status", code: code)
                let after = ProcessInfo.processInfo.systemUptime
                var gate = client.reminderGate
                gate.release(at: before)
                if interrupted != (playing ? 1 : 0) || gate.available(at: before + 0.99, voiceActive: false) {
                    print("reminder too early after \(code), playing=\(playing)")
                    failures += 1
                }
                if !playing {
                    var withInput = gate
                    if withInput.suppress([3000], at: before + 0.1) ||
                        withInput.reserve(at: before + 0.99, voiceActive: false) {
                        print("microphone shortened \(code) protection or was muted")
                        failures += 1
                    }
                    if !withInput.available(at: after + 1, voiceActive: false) {
                        print("early input blocked recovery after \(code)")
                        failures += 1
                    }
                    let later = after + 1.1
                    if withInput.suppress([3000], at: later) ||
                        withInput.available(at: later + 0.649, voiceActive: false) ||
                        !withInput.reserve(at: later + 0.65, voiceActive: false) {
                        print("later input did not defer the reminder for 650 ms after \(code)")
                        failures += 1
                    }
                }
                if !gate.reserve(at: after + 1, voiceActive: false) {
                    print("reminder did not resume after \(code)")
                    failures += 1
                }
            }
        }

        // No socket is attached. Force a send failure on the terminal receipt.
        client = LiveClient(url: url, ownsIdentity: false)
        client.status = { notes.append($0) }
        try event("ready")
        try event("begin", 5)
        client.outgoing = Array(repeating: .string(""), count: 64)
        try event("end", 5)
        check("网络发送拥堵")
        client = LiveClient(url: url, ownsIdentity: false)
        client.status = { notes.append($0) }
        try event("ready")
        notes.removeAll()
        try event("begin", 6)
        client.audio?.rejectPacket = true
        do {
            try packet(6)
            fatalError("expected enqueue failure")
        } catch let error as ClientFailure where error.description == "rejected" {
            guard notes.isEmpty && client.accepted == 0 else {
                print("expected no playback note or credit for rejected packet")
                exit(1)
            }
        }
        guard failures == 0 else { exit(1) }
        print("LiveClient voice status passed")
    }
}

// Linux test double for LiveClient's serial queue. Tests already drive events
// synchronously. DispatchWorkItem cancellation and execution use libdispatch.
final class DispatchQueue {
    struct Deadline {
        let delay: Double
        static func now() -> Self { Self(delay: 0) }
        static func + (lhs: Self, rhs: Double) -> Self { Self(delay: lhs.delay + rhs) }
    }
    private var clock = 0.0
    private var timers: [(Double, DispatchWorkItem)] = []
    var hasTimer: Bool { timers.contains { !$0.1.isCancelled } }
    init(label: String) {}
    func async(execute: () -> Void) { execute() }
    func sync<T>(execute: () -> T) -> T { execute() }
    func asyncAfter(deadline: Deadline, execute: @escaping () -> Void) {
        asyncAfter(deadline: deadline, execute: DispatchWorkItem(block: execute))
    }
    func asyncAfter(deadline: Deadline, execute: DispatchWorkItem) {
        timers.append((clock + deadline.delay, execute))
    }
    func advance(_ seconds: Double) {
        clock += seconds
        let due = timers.filter { $0.0 <= clock }
        timers.removeAll { $0.0 <= clock }
        for (_, item) in due where !item.isCancelled { item.perform() }
    }
}

// Never connect, record or play audio. Drive completion from each assertion sequence.
final class AudioPipeline {
    struct Engine { var isRunning = true }
    var engine = Engine()
    var enqueued = 0, ends = 0, stops = 0
    var onCompleted: ((Int) -> Void)?, onPCM: (([Int16]) -> Void)?, onFailure: ((String) -> Void)?
    init(queue: DispatchQueue, diagnosticSessionID: String?) {}
    func start(microphone: Bool) throws {}
    func begin(diagnosticID: Int) throws {}
    func traceFirstPacket(bytes: Int) {}
    var rejectPacket = false
    func enqueue(_ data: Data) throws {
        if rejectPacket { throw ClientFailure("rejected") }
        enqueued += 1
    }
    func end() { ends += 1 }
    func stop() { stops += 1 }
}
struct ClientFailure: Error { let description: String; init(_ message: String) { description = message } }
func metadata(_ event: String, _ fields: [String: Any]) {}
struct OpusEncoder {
    init(rate: Int) throws {}
    func encode(_ pcm: [Int16]) throws -> Data { fatalError() }
}
struct DeviceIdentity {
    let credential: String, deviceID: String, clientType: String
    static func prepare(session: URLSession, endpoint: URL, profile: String, kind: String) async throws -> Self { fatalError() }
}
final class RealtimeFixture {
    var sendPCM: (([Int16]) -> Void)?, done: ((Bool) -> Void)?
    var index = 0, interruptions = 0, completions = 0
    init(path: String, queue: DispatchQueue) throws { precondition(path.isEmpty) }
    func start() {}
    func stop() {}
    func interrupted() { interruptions += 1 }
    func progress(samples: Int, outputIndex: Int) {}
    func outputCompleted(index: Int, generatedText: String) { completions += 1 }
}
#endif
