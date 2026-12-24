import Foundation
import AVFoundation

final class LiveClient: @unchecked Sendable {
    static let idleStatus = "对话中 · 可以自由说话和插话"
    let queue = DispatchQueue(label: "family.output.live")
    let url: URL, plan: String?
    let ownsIdentity: Bool, deviceProfile: String
    let speakerTest: Bool, speakerEnabled: Bool
    private var reminderGate = ReminderAudioGate()
    var interruptReminder: (() -> Void)?
    var reminderOffered: ((ReminderOffer) -> Void)?
    var reminderAccepted: (() -> Void)?
    private var awaitingReminders = false

    func acceptReminders(_ event: [String:String]) {
        queue.async {
            guard self.ready, !self.closed, let session = self.sessionID,
                  event["session_id"] == session else { return }
            self.awaitingReminders = true
            self.send(event)
        }
    }

    // Called only from the foreground UI. No callback on queue waits for main.
    func reminderAvailable() -> Bool {
        queue.sync { ready && !closed && reminderGate.available(at: ProcessInfo.processInfo.systemUptime, voiceActive: active) }
    }
    func reserveReminder() -> Bool {
        queue.sync { ready && !closed && reminderGate.reserve(at: ProcessInfo.processInfo.systemUptime, voiceActive: active) }
    }
    func releaseReminder() {
        queue.async { self.reminderGate.release(at: ProcessInfo.processInfo.systemUptime) }
    }

    private var sessionID: String?
    private var device: DeviceIdentity?
    var homeworkEvent: ((HomeworkEvent) -> Void)?
    var status: ((String) -> Void)?, ended: ((Bool) -> Void)?
    var speakerStatus: ((String) -> Void)?
    // All guide events, including prepare, are ordered on queue. UI callbacks carry
    // the connection generation, never parsed presentation text.
    var speakerGuideEvent: ((SpeakerGuide.Event, Int) -> Void)?
    let generation: Int
    private var speakerObservation = SpeakerObservationState()
    private var session: URLSession?, socket: URLSessionWebSocketTask?, audio: AudioPipeline?, encoder: OpusEncoder?
    private var closed = false, ready = false, sending = false
    private var active = false, sealed = false, identity = 0, accepted = 0, completed = 0
    private var playbackTimeout: DispatchWorkItem?
    private var playbackOwnsNote = false
    private var draining = false, drainStarted = 0.0
    private var outgoing: [URLSessionWebSocketTask.Message] = [], input: [Int16] = []
    private var fixture: RealtimeFixture?, outputIndex = -1, transcript = ""
    init(url: URL, plan: String? = nil, ownsIdentity: Bool = true, deviceProfile: String = "default", speakerTest: Bool = false, speakerEnabled: Bool = true, generation: Int = 0) {
        self.url = url; self.plan = plan; self.ownsIdentity = ownsIdentity; self.deviceProfile = deviceProfile
        self.speakerTest = speakerTest; self.speakerEnabled = speakerEnabled; self.generation = generation
    }
    func start() { queue.async { self.pair() } }
    func stop() { queue.async { self.finish(true) } }
    func prepareSpeakerStep() { queue.async {
        guard self.speakerTest, self.speakerEnabled, self.ready, !self.closed else { return }
        self.speakerGuideEvent?(.prepare, self.generation)
    } }
    private func pair() {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.connectionProxyDictionary = [:]; cfg.httpCookieStorage = nil; cfg.urlCache = nil
        let session = URLSession(configuration: cfg); self.session = session
        var parts = URLComponents(url: url, resolvingAgainstBaseURL: false)!
        parts.scheme = "http"; parts.path = "/pair"
        var request = URLRequest(url: parts.url!); request.httpMethod = "POST"; request.timeoutInterval = 8
        status?("正在连接…")
        let owned = ownsIdentity, profile = deviceProfile, kind = plan == nil ? "mac_native" : "mac_fixture"
        Task { [weak self] in
            do {
                var pairRequest = request
                var device: DeviceIdentity?
                if owned {
                    device = try await DeviceIdentity.prepare(session: session, endpoint: request.url!, profile: profile, kind: kind)
                    pairRequest.setValue("Bearer " + device!.credential, forHTTPHeaderField: "Authorization")
                    pairRequest.setValue("application/json", forHTTPHeaderField: "Content-Type")
                    pairRequest.httpBody = try JSONSerialization.data(withJSONObject: ["device_id": device!.deviceID, "client_version": "ownership-v1"])
                }
                let (data, response) = try await session.data(for: pairRequest)
                guard (response as? HTTPURLResponse)?.statusCode == 200, data.count <= 1024,
                      let value = try JSONSerialization.jsonObject(with: data) as? [String: Any],
                      let ticket = value["ticket"] as? String,
                      ticket.range(of: "^[A-Za-z0-9_-]{43}$", options: .regularExpression) != nil else { throw ClientFailure("pair_unavailable") }
                if let device, value["device_id"] as? String != device.deviceID { throw ClientFailure("pair_identity_mismatch") }
                if let device { metadata("live.terminal_authenticated", ["device_id": device.deviceID, "client_type": device.clientType]) }
                self?.queue.async { [weak self, device] in self?.connect(ticket, device: device) }
            } catch { self?.queue.async { [weak self] in self?.fail("连接未成功，请稍后重新开始。") } }
        }
    }
    private func connect(_ ticket: String, device: DeviceIdentity?) {
        guard !closed, let session else { return }
        self.device = device
        var request = URLRequest(url: url); request.setValue("Bearer " + ticket, forHTTPHeaderField: "Authorization")
        let socket = session.webSocketTask(with: request); socket.maximumMessageSize = 16384
        self.socket = socket; socket.resume(); receive()
        queue.asyncAfter(deadline: .now() + 15) { [weak self] in
            guard let self, !self.closed, !self.ready else { return }; self.fail("连接超时，可重新开始。")
        }
    }
    private func send(_ event: [String: Any]) {
        var scoped = event
        if let sessionID { scoped["session_id"] = sessionID }
        guard let data = try? JSONSerialization.data(withJSONObject: scoped), let text = String(data: data, encoding: .utf8) else { return }
        enqueue(.string(text))
    }
    private func enqueue(_ value: URLSessionWebSocketTask.Message) {
        guard !closed else { return }
        guard outgoing.count < 64 else { fail("网络发送拥堵，可重新开始。"); return }
        outgoing.append(value); pump()
    }
    private func pump() {
        guard !closed, !sending, !outgoing.isEmpty, let socket else { return }
        sending = true; let value = outgoing.removeFirst()
        Task { [weak self] in
            do { try await socket.send(value); self?.queue.async { [weak self] in self?.sending = false; self?.pump() } }
            catch { self?.queue.async { [weak self] in self?.fail("连接已结束，可重新开始。") } }
        }
    }
    private func receive() {
        guard !closed, let socket else { return }
        Task { [weak self] in
            do {
                let value = try await socket.receive()
                self?.queue.async { [weak self] in
                    guard let self, !self.closed else { return }
                    do { try self.message(value); self.receive() }
                    catch { metadata("live.client_error", ["code": (error as? ClientFailure)?.description ?? "invalid_message"]); self.fail("本轮连接异常，可重新开始。") }
                }
            } catch { self?.queue.async { [weak self] in self?.fail("连接已结束，可重新开始。") } }
        }
    }
    // A new turn or error takes priority over callbacks from the previous reply.
    private func turnNote(_ text: String) {
        playbackOwnsNote = false
        status?(text)
    }
    private func message(_ message: URLSessionWebSocketTask.Message) throws {
        switch message {
        case .data(let data):
            guard data.count > 4, data.count <= 4004 else { throw ClientFailure("packet_size") }
            let id = data.prefix(4).reduce(0) { ($0 << 8) | Int($1) }
            guard id == identity, active else { metadata("live.retired_packet", ["id": id]); return }
            guard !sealed, accepted - completed < 24000 else { throw ClientFailure("packet_window") }
            if accepted == 0 { audio?.traceFirstPacket(bytes: data.count - 4) }
            guard let audio else { throw ClientFailure("missing_audio") }
            guard audio.engine.isRunning else { fail("音频播放已中断，请重新开始对话。"); return }
            try audio.enqueue(Data(data.dropFirst(4))); accepted += 1440
            if playbackTimeout == nil { watchPlayback() }
            if accepted == 1440 && playbackOwnsNote { status?("正在播放小满的回复，可以插话。") }
        case .string(let text):
            guard let data = text.data(using: .utf8), data.count <= 16384,
                  let event = try JSONSerialization.jsonObject(with: data) as? [String: Any] else { throw ClientFailure("control") }
            if ownsIdentity {
                guard let scope = event["session_id"] as? String,
                      scope.range(of: "^[a-f0-9]{32}$", options: .regularExpression) != nil else { throw ClientFailure("session_scope_missing") }
                if event["type"] as? String == "ready", sessionID == nil {
                    sessionID = scope; metadata("live.session_bound", ["session_id": scope])
                } else if scope != sessionID { throw ClientFailure("session_scope_mismatch") }
            }
            switch event["type"] as? String {
            case "ready":
                guard !ready else { throw ClientFailure("duplicate_ready") }
                if speakerTest {
                    guard ownsIdentity else { throw ClientFailure("speaker_identity_required") }
                    try SpeakerObservationState.validateReady(event, enabled: speakerEnabled)
                }
                let audio = AudioPipeline(queue: queue, diagnosticSessionID: sessionID); self.audio = audio; encoder = try OpusEncoder(rate: 16000)
                audio.onPCM = { [weak self] in self?.inputPCM($0) }
                audio.onFailure = { [weak self] _ in self?.fail("音频设备发生变化，请重新开始。") }
                try audio.start(microphone: plan == nil)
                ready = true; status?("对话中 · 插话后播完已收到的尾音，再接新回复")
                if let device, let endpoint = ReminderEndpoint(url: url, device: device.deviceID, credential: device.credential),
                   let offer = ReminderOffer(event: event, endpoint: endpoint, kind: device.clientType, speakerTest: speakerTest) {
                    reminderOffered?(offer)
                }
                if event["homework"] as? Bool == true, !speakerTest, plan == nil,
                   let device, device.clientType == "mac_native", let sessionID,
                   let endpoint = HomeworkEndpoint(url: url, device: device.deviceID,
                                                   credential: device.credential, session: sessionID) {
                    homeworkEvent?(.ready(endpoint))
                }
                if speakerTest { speakerGuideEvent?(.ready, generation) }
                metadata("live.client_ready", ["microphone": plan == nil, "basis": "CoreAudio_dataPlayedBack"])
                if let plan {
                    let fixture = try RealtimeFixture(path: plan, queue: queue); self.fixture = fixture
                    fixture.sendPCM = { [weak self] in self?.inputPCM($0) }
                    fixture.done = { [weak self] success in self?.queue.asyncAfter(deadline: .now() + 0.3) { [weak self] in self?.finish(success) } }
                    fixture.start()
                }
            case "speaker_observation":
                guard ready, !speakerTest || speakerEnabled else { throw ClientFailure("unexpected_speaker_observation") }
                let observation = try SpeakerObservation.validate(event)
                if speakerTest {
                    speakerGuideEvent?(.observation(observation), generation)
                    if let value = speakerObservation.apply(observation) { speakerStatus?(value) }
                }
            case "begin":
                guard ready, !active, let id = event["id"] as? Int, id > identity else { throw ClientFailure("begin_identity") }
                if reminderGate.reserved { interruptReminder?() }
                identity = id; accepted = 0; completed = 0; active = true; sealed = false; draining = false; transcript = ""
                playbackOwnsNote = true
                outputIndex = fixture?.index ?? -1
                try audio?.begin(diagnosticID: id); let token = id
                if speakerTest { speakerGuideEvent?(.playback(true), generation) }
                audio?.onCompleted = { [weak self] samples in
                    guard let self, !self.closed, self.active, self.identity == token else { return }
                    guard self.audio?.engine.isRunning == true else { self.fail("音频播放已中断，请重新开始对话。"); return }
                    guard samples >= self.completed, samples <= self.accepted else { self.fail("播放回报异常，可重新开始。"); return }
                    if self.completed == 0 && samples > 0 {
                        metadata("live.output_first_complete", ["id": token, "samples": samples])
                    }
                    if samples > self.completed {
                        self.completed = samples
                        self.watchPlayback()
                    }
                    self.receipt()
                    if self.sealed && self.completed == self.accepted { self.played() }
                    else { self.fixture?.progress(samples: samples, outputIndex: self.outputIndex) }
                }
                metadata("live.output_begin", ["id": id])
            case "drain":
                guard let id = event["id"] as? Int, let target = event["sent"] as? Int,
                      id > 0, id == identity, target == accepted else { throw ClientFailure("drain_boundary") }
                guard !draining else { return }
                draining = true
                // The server may send drain while our "played" receipt is in flight.
                // Acknowledge that boundary without finishing playback a second time.
                guard active else { receipt(terminal: "drained"); return }
                // WebSocket ordering guarantees all sealed packets arrived first.
                // Do not stop/reset the player until dataPlayedBack covers them.
                sealed = true
                drainStarted = ProcessInfo.processInfo.systemUptime
                metadata("live.output_drain", ["id": id, "completed": completed, "accepted": accepted,
                    "remaining_ms": Double(accepted - completed) / 24])
                if completed == accepted { played() }
                else if playbackOwnsNote { status?("正在播完刚才的尾音 · 你可以继续说话") }
            case "end":
                guard active, event["id"] as? Int == identity else { throw ClientFailure("end_identity") }
                sealed = true; transcript = event["generated_text"] as? String ?? ""
                guard transcript.count <= 4096 else { throw ClientFailure("text_bound") }
                if completed == accepted { played() }
            case "status":
                if let code = event["code"] as? String, code == "thinking" || code == "listening" {
                    reminderGate.deferForTurn(at: ProcessInfo.processInfo.systemUptime)
                    if reminderGate.reserved { interruptReminder?() }
                }
                switch event["code"] as? String {
                case "reminder_ready" where awaitingReminders:
                    awaitingReminders = false
                    reminderAccepted?()
                case "listening": turnNote("正在听…")
                case "thinking":
                    if speakerTest { speakerGuideEvent?(.responseWaiting(true), generation) }
                    turnNote("小满正在想…")
                case "turn_failed":
                    if speakerTest { speakerGuideEvent?(.responseWaiting(false), generation) }
                    turnNote("这次回复未完成，可以继续说话。")
                case "drain_failed": fail("未收到播放完成确认，请重新开始。")
                case "input_too_long":
                    if speakerTest { speakerGuideEvent?(.inputTooLong, generation) }
                    turnNote("这句话较长，请分几句说。")
                default:
                    // active stays true until the final playback or drain receipt.
                    if let update = HomeworkEvent(status: event["code"] as? String, active: active) {
                        homeworkEvent?(update)
                    }
                }
            default: throw ClientFailure("unknown_control")
            }
        @unknown default: throw ClientFailure("unknown_message")
        }
    }
    // Only playback progress can extend the deadline while audio is pending.
    private func watchPlayback() {
        playbackTimeout?.cancel()
        playbackTimeout = nil
        guard completed < accepted else { return }
        let item = DispatchWorkItem { [weak self] in
            self?.fail("无法确认播放进度，请重新开始。")
        }
        playbackTimeout = item
        queue.asyncAfter(deadline: .now() + 4, execute: item)
    }
    private func receipt(terminal: String = "progress") {
        send(["type": "receipt", "id": identity, "completed": completed, "accepted": accepted,
              "basis": "CoreAudio_dataPlayedBack", "terminal": terminal])
    }
    private func played() {
        receipt(terminal: draining ? "drained" : "played"); active = false; audio?.end()
        if speakerTest { speakerGuideEvent?(.playback(false), generation) }
        metadata(draining ? "live.output_drained" : "live.output_played", ["id": identity, "samples": completed,
            "drain_ms": draining ? Int((ProcessInfo.processInfo.systemUptime - drainStarted) * 1000) : 0])
        if !closed && playbackOwnsNote { status?(Self.idleStatus) }
        if draining { fixture?.interrupted() }
        else { fixture?.outputCompleted(index: outputIndex, generatedText: transcript) }
    }
    private func inputPCM(_ pcm: [Int16]) {
        guard ready, !closed, let encoder else { return }
        guard input.count + pcm.count <= 8000 else { fail("麦克风处理拥堵，可重新开始。"); return }
        if interruptReminder != nil && reminderGate.suppress(pcm, at: ProcessInfo.processInfo.systemUptime) {
            input.append(contentsOf: repeatElement(Int16(0), count: pcm.count))
        } else {
            input.append(contentsOf: pcm)
        }
        do {
            while input.count >= 320 {
                let frame = Array(input.prefix(320)); input.removeFirst(320)
                enqueue(.data(try encoder.encode(frame)))
            }
        } catch { fail("麦克风编码失败，可重新开始。") }
    }
    private func fail(_ message: String) { guard !closed else { return }; status?(message); finish(false) }
    private func finish(_ success: Bool) {
        guard !closed else { return }; closed = true; ready = false; device = nil
        playbackTimeout?.cancel(); playbackTimeout = nil
        speakerObservation = SpeakerObservationState()
        if speakerTest { speakerStatus?(""); speakerGuideEvent?(.disconnected, generation) }
        fixture?.stop(); audio?.stop(); outgoing.removeAll(); input.removeAll()
        socket?.cancel(with: .normalClosure, reason: nil); session?.invalidateAndCancel()
        metadata("live.client_closed", ["success": success]); ended?(success)
    }
}
