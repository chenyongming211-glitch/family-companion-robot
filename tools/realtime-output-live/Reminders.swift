import Foundation
import CoreFoundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

enum ReminderError: Error { case invalid, unavailable, stale }
enum ReminderProof: String { case received, played, confirmed }
enum ReminderAction: Equatable {
    case list, claim, receipt(String, ReminderProof)
}

private func reminderID(_ s: String) -> Bool {
    s.utf8.count == 32 && s.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
}

// Only a native voice session may offer reminder commands. JSON numbers
// bridge to Bool in Swift, so explicitly require the JSON boolean type.
struct ReminderOffer {
    let endpoint: ReminderEndpoint
    let session: String

    init?(event: [String:Any], endpoint: ReminderEndpoint, kind: String, speakerTest: Bool) {
        guard kind == "mac_native", !speakerTest, event["type"] as? String == "ready",
              let flag = event["reminders"] as? NSNumber, CFGetTypeID(flag) == CFBooleanGetTypeID(), flag.boolValue,
              let session = event["session_id"] as? String, reminderID(session) else { return nil }
        self.endpoint = endpoint
        self.session = session
    }
}

struct ReminderEndpoint: Equatable {
    private let base: URL
    private let device, credential: String

    init?(url: URL, device: String, credential: String) {
        guard let port = url.port, (1024...65535).contains(port),
              url.absoluteString == "ws://127.0.0.1:\(port)/live",
              let base = URL(string: "http://127.0.0.1:\(port)/reminders"),
              device.hasPrefix("dev_"), reminderID(String(device.dropFirst(4))),
              credential.utf8.count == 43,
              credential.range(of: "^[A-Za-z0-9_-]{43}$", options: .regularExpression) != nil else { return nil }
        self.base = base
        self.device = device
        self.credential = credential
    }

    func request(_ action: ReminderAction) throws -> URLRequest {
        var req = URLRequest(url: base, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 5)
        req.setValue("Bearer " + credential, forHTTPHeaderField: "Authorization")
        req.setValue(device, forHTTPHeaderField: "X-Device-ID")
        switch action {
        case .list: break
        case .claim:
            req.httpMethod = "POST"
            req.url = base.appendingPathComponent("claim")
        case let .receipt(id, proof):
            guard reminderID(id) else { throw ReminderError.invalid }
            req.httpMethod = "POST"
            req.url = base.appendingPathComponent("receipt")
            req.setValue(id, forHTTPHeaderField: "X-Reminder-Delivery")
            req.setValue(proof.rawValue, forHTTPHeaderField: "X-Reminder-Receipt")
        }
        return req
    }

    func fetch(_ action: ReminderAction, using session: URLSession) async throws -> Data {
        let req = try request(action)
        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse, http.url == req.url else { throw ReminderError.invalid }
        switch http.statusCode {
        case 401, 403, 404: throw ReminderError.unavailable
        case 200 where data.count <= 1 << 20: return data
        default: throw ReminderError.invalid
        }
    }
}

struct ReminderItem: Decodable {
    enum Status: String, Decodable {
        case scheduled, due, claimed, received, played, confirmed, missed, unconfirmed, canceled
    }
    let id, text, recipient, zone, due: String
    let status: Status
    let delivery_id: String?

    var instant: Date? {
        let format = ISO8601DateFormatter()
        if due.contains(".") { format.formatOptions.insert(.withFractionalSeconds) }
        return format.date(from: due)
    }

    var valid: Bool {
        reminderID(id) && !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
        text.utf8.count <= 512 && text.rangeOfCharacter(from: .controlCharacters) == nil &&
        recipient == "self" && zone == "Asia/Shanghai" && instant != nil
    }

    var canReplay: Bool { status == .missed || status == .unconfirmed || status == .played || status == .confirmed }
}

// This foreground inbox owns neither a voice socket nor a microphone.
// Every network continuation must still belong to this foreground activation.
@MainActor
final class ReminderInbox {
    private struct List: Decodable { let items: [ReminderItem] }
    private struct Result: Decodable { let status: String }
    private struct Delivery: Equatable { let id, token: String }
    private let isCurrent, canSpeak: () -> Bool
    private let request: (ReminderAction) async throws -> Data
    private let speak: (String, @escaping (Bool) -> Void) -> Bool
    private let stop: () -> Void
    private enum Choice { case confirm(String), replay(String) }
    private var choice: Choice?
    private var verified = false

    func canAdvertise(_ accepted: ReminderEndpoint?, endpoint: ReminderEndpoint, hasVoice: Bool) -> Bool {
        verified && isCurrent() && hasVoice && accepted == endpoint
    }

    // The live socket and the foreground list can be ready in either order.
    func accept(_ pending: inout ReminderOffer?, endpoint: ReminderEndpoint, hasVoice: Bool) -> [String:String]? {
        guard let offer = pending, canAdvertise(offer.endpoint, endpoint: endpoint, hasVoice: hasVoice) else { return nil }
        pending = nil
        return ["type":"reminder_ready", "session_id":offer.session]
    }
    private var generation = 0, busy = false
    private var played: [String:String] = [:]
    private var seen: [String] = []
    private var pending, finished: Delivery?
    private var speech: UUID?
    private(set) var items: [ReminderItem] = []
    private(set) var unavailable = false
    private(set) var uncertain = false
    var onChange: (() -> Void)?
    var speaking: Bool { speech != nil }

    init(isCurrent: @escaping () -> Bool, canSpeak: @escaping () -> Bool,
         request: @escaping (ReminderAction) async throws -> Data,
         speak: @escaping (String, @escaping (Bool) -> Void) -> Bool,
         stop: @escaping () -> Void) {
        self.isCurrent = isCurrent
        self.canSpeak = canSpeak
        self.request = request
        self.speak = speak
        self.stop = stop
    }

    func reset() {
        suspend()
        played = [:]
        seen = []
    }

    // Keep only opaque de-duplication and pending confirmation keys. They
    // cannot enable a button until an authenticated list again shows played.
    func suspend() {
        verified = false
        generation += 1
        choice = nil
        busy = false
        pending = nil
        finished = nil
        items = []
        unavailable = false
        uncertain = false
        interrupt()
    }

    func interrupt() {
        if speaking { speech = nil; stop() }
    }

    func canConfirm(_ id: String) -> Bool {
        played[id] != nil && items.contains { $0.id == id && $0.status == .played }
    }

    private func load(_ action: ReminderAction, _ epoch: Int) async throws -> Data {
        guard epoch == generation, isCurrent() else { throw ReminderError.stale }
        let data = try await request(action)
        guard epoch == generation, isCurrent() else { throw ReminderError.stale }
        return data
    }

    private func receipt(_ item: Delivery, _ proof: ReminderProof, _ epoch: Int) async throws {
        let data = try await load(.receipt(item.token, proof), epoch)
        guard try JSONDecoder().decode(Result.self, from: data).status == proof.rawValue else {
            throw ReminderError.invalid
        }
    }

    private func run(_ body: (Int) async throws -> Void) async {
        guard !busy else { return }
        let epoch = generation
        busy = true
        do {
            try await body(epoch)
        } catch {
            guard generation == epoch else { return }
            if error as? ReminderError == .unavailable {
                reset()
                unavailable = true
            } else {
                suspend()
                uncertain = true
            }
            onChange?()
            return
        }
        guard generation == epoch else { return }
        busy = false
        uncertain = false
        unavailable = false
        onChange?()
        let next = choice
        choice = nil
        switch next {
        case .confirm(let id): await confirm(id)
        case .replay(let id): await replay(id)
        case nil: break
        }
    }

    private func refresh(_ epoch: Int) async throws {
        let data = try await load(.list, epoch)
        let rows = try JSONDecoder().decode(List.self, from: data).items
        guard rows.count <= 128, Set(rows.map(\.id)).count == rows.count,
              rows.allSatisfy({ $0.valid && $0.delivery_id == nil }) else { throw ReminderError.invalid }
        verified = true
        items = rows.filter { $0.status != .canceled }
        played = played.filter { key, _ in items.contains { $0.id == key && $0.status == .played } }
    }

    private func play(_ row: ReminderItem, delivery: Delivery?) {
        guard !speaking, isCurrent(), canSpeak() else { return }
        let nonce = UUID()
        speech = nonce
        let started = speak("小满提醒你，" + row.text) { [weak self] completed in
            guard let self, self.speech == nonce else { return }
            self.speech = nil
            if completed && self.isCurrent() { self.finished = delivery }
        }
        // Failure to reserve output is not an interrupted playback. Keep
        // the claim until the next authenticated list says it has expired.
        guard started else { speech = nil; return }
        if let delivery {
            pending = nil
            seen.append(delivery.token)
            if seen.count > 128 { seen.removeFirst() }
        }
    }

    func poll() async {
        await run { epoch in
            if let done = finished {
                played[done.id] = done.token
                try await receipt(done, .played, epoch)
                finished = nil
            }
            try await refresh(epoch)
            guard !speaking else { return }
            if let waiting = pending {
                guard let row = items.first(where: { $0.id == waiting.id && $0.status == .received }) else {
                    pending = nil
                    return
                }
                play(row, delivery: waiting)
                return
            }
            guard finished == nil, items.contains(where: { $0.status == .due }), canSpeak() else { return }
            let data = try await load(.claim, epoch)
            if try JSONDecoder().decode(Result.self, from: data).status == "empty" { return }
            let row = try JSONDecoder().decode(ReminderItem.self, from: data)
            guard row.valid, row.status == .claimed, let key = row.delivery_id, reminderID(key),
                  !seen.contains(key) else { return }
            let delivery = Delivery(id: row.id, token: key)
            try await receipt(delivery, .received, epoch)
            pending = delivery
            play(row, delivery: delivery)
        }
    }

    func confirm(_ id: String) async {
        guard canConfirm(id), let token = played[id] else { return }
        if busy { choice = .confirm(id); return }
        await run { epoch in
            try await receipt(Delivery(id: id, token: token), .confirmed, epoch)
            played.removeValue(forKey: id)
        }
    }

    // Hearing an old reminder by choice never changes its original delivery evidence.
    func replay(_ id: String) async {
        guard !speaking, pending == nil, finished == nil else { return }
        if busy { choice = .replay(id); return }
        await run { epoch in
            try await refresh(epoch)
            if let row = items.first(where: { $0.id == id && $0.canReplay }) {
                play(row, delivery: nil)
            }
        }
    }
}

// Lives on the client's serial audio queue. Never starts or reopens capture.
struct ReminderAudioGate {
    private(set) var reserved = false
    private var quietAfter = 0.0, tailUntil = 0.0

    func available(at now: Double, voiceActive: Bool) -> Bool {
        !reserved && !voiceActive && now >= quietAfter && now >= tailUntil
    }

    mutating func reserve(at now: Double, voiceActive: Bool) -> Bool {
        guard available(at: now, voiceActive: voiceActive) else { return false }
        reserved = true
        return true
    }

    mutating func release(at now: Double) {
        guard reserved else { return }
        reserved = false
        tailUntil = now + 0.25
    }

    mutating func deferForTurn(at now: Double) {
        quietAfter = max(quietAfter, now + 1)
    }

    mutating func suppress(_ samples: [Int16], at now: Double) -> Bool {
        if reserved || now < tailUntil { return true }
        if samples.contains(where: { $0.magnitude >= 1200 }) { quietAfter = max(quietAfter, now + 0.65) }
        return false
    }
}
