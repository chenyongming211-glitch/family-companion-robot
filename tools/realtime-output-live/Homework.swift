import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

enum HomeworkAction {
    case read
    case submit(Data, task: String, request: String, base: String?)
    case cancel(String)
    case clear(String)
}

enum HomeworkEvent {
    case ready(HomeworkEndpoint), changed, idle

    init?(status: String?, active: Bool) {
        switch status {
        case "homework_changed": self = .changed
        case "homework_idle" where !active: self = .idle
        default: return nil
        }
    }
}

enum HomeworkError: Error {
    case invalid, tooLarge, stale, unavailable, busy, uncertain

    var message: String {
        switch self {
        case .tooLarge: return "图片太大，请裁到一道题后再选。"
        case .stale: return "题目已更新，请刷新后再操作。"
        case .unavailable: return "本次连接无法检查作业，请重新开始对话。"
        case .busy: return "正在处理其他图片，稍后请刷新查看。"
        case .invalid, .uncertain: return "暂时无法确认结果。请先刷新，不用重复提交。"
        }
    }
}

// The only destination is the active voice client's loopback tunnel.
struct HomeworkEndpoint {
    private let url: URL
    private let device, credential, session: String

    init?(url: URL, device: String, credential: String, session: String) {
        guard url.scheme == "ws", url.host == "127.0.0.1", let port = url.port,
              (1024...65535).contains(port), url.absoluteString == "ws://127.0.0.1:\(port)/live",
              let target = URL(string: "http://127.0.0.1:\(port)/homework") else { return nil }
        self.url = target
        self.device = device
        self.credential = credential
        self.session = session
    }

    func request(_ action: HomeworkAction) throws -> URLRequest {
        var target = url
        if case .cancel = action { target.appendPathComponent("cancel") }
        var req = URLRequest(url: target, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 20)
        req.setValue("Bearer " + credential, forHTTPHeaderField: "Authorization")
        req.setValue(device, forHTTPHeaderField: "X-Device-ID")
        req.setValue(session, forHTTPHeaderField: "X-Session-ID")
        switch action {
        case .read: break
        case let .submit(photo, task, id, base):
            guard !photo.isEmpty, photo.count <= 8 << 20 else { throw HomeworkError.tooLarge }
            req.httpMethod = "POST"
            req.setValue("image/jpeg", forHTTPHeaderField: "Content-Type")
            req.setValue(task, forHTTPHeaderField: "X-Homework-Task")
            req.setValue(id, forHTTPHeaderField: "X-Homework-Request")
            req.setValue(base, forHTTPHeaderField: "X-Homework-Base")
            req.httpBody = photo
        case let .cancel(base), let .clear(base):
            req.httpMethod = target == url ? "DELETE" : "POST"
            req.setValue(base, forHTTPHeaderField: "X-Homework-Base")
        }
        return req
    }
}

struct HomeworkResult: Decodable {
    enum Status: String, Decodable { case empty, pending, ready, retake, unknown, failed, canceled }
    let status: Status
    let ref, taskID, requestID, verdict, hint, clarification: String?
    let version: Int?
    private enum CodingKeys: String, CodingKey {
        case status, ref, verdict, hint, clarification, version
        case taskID = "task_id", requestID = "request_id"
    }

    static func parse(_ data: Data) throws -> Self {
        guard data.count <= 16 << 10 else { throw HomeworkError.invalid }
        let value = try JSONDecoder().decode(Self.self, from: data)
        if value.status == .empty {
            guard value.ref == nil && value.taskID == nil else { throw HomeworkError.invalid }
            return value
        }
        guard let ref = value.ref, (1...2048).contains(ref.utf8.count),
              ref.utf8.allSatisfy({ (48...57).contains($0) || (65...90).contains($0) ||
                                     (97...122).contains($0) || $0 == 45 || $0 == 95 }),
              UUID(uuidString: value.taskID ?? "") != nil,
              UUID(uuidString: value.requestID ?? "") != nil,
              (value.version ?? 0) > 0 else { throw HomeworkError.invalid }
        switch value.status {
        case .ready:
            guard ["correct", "incorrect", "partial", "unanswered"].contains(value.verdict ?? ""),
                  value.hint?.isEmpty == false else { throw HomeworkError.invalid }
        case .retake:
            guard value.verdict == "insufficient", value.clarification?.isEmpty == false else { throw HomeworkError.invalid }
        default: break
        }
        return value
    }

    var poll: Bool { status == .pending }
    var message: String {
        switch status {
        case .empty: return "选一张只含一道题的照片，确认后再发送。"
        case .pending: return "正在检查这道题。你可以继续聊天。"
        case .ready:
            let title = ["correct": "做对了", "incorrect": "再检查一下", "partial": "有一部分做对了", "unanswered": "一起想一想"]
            return (title[verdict ?? ""] ?? "提示") + "\n" + (hint ?? "")
        case .retake: return "需要补充信息\n" + (clarification ?? "")
        case .unknown: return "上次检查结果未确认，没有自动重试。"
        case .failed: return "这次没能完成检查，可以重新选图。"
        case .canceled: return "检查已取消。可以换题或清除这道题。"
        }
    }
}

// Owned by the window. Results from a superseded read, a dismissed image
// picker or an earlier connection must never replace the current task.
struct HomeworkFlow {
    private(set) var generation = 0
    private(set) var current: HomeworkResult?
    private(set) var busy = false
    private var refreshPending = false
    enum Read { case none, now, poll }

    // A voice change can invalidate even an in-flight GET. Finish the user's
    // operation first, then read once, without replaying any write.
    mutating func nextRead(changed: Bool = false, hasDraft: Bool) -> Read {
        if changed { refreshPending = true }
        guard !busy, !hasDraft else { return .none }
        if refreshPending {
            refreshPending = false
            return .now
        }
        return current?.poll == true ? .poll : .none
    }

    mutating func begin() -> Int {
        busy = true
        generation += 1
        return generation
    }

    mutating func finish() { busy = false }

    mutating func receive(_ result: HomeworkResult, for token: Int, action: HomeworkAction = .read) -> Bool {
        guard generation == token else { return false }
        switch action {
        case .read: break
        case let .submit(_, task, id, _):
            guard result.taskID == task, result.requestID == id else { return false }
        case let .cancel(base):
            guard result.status == .canceled, result.ref == base else { return false }
        case .clear:
            guard result.status == .empty else { return false }
        }
        current = result
        finish()
        return true
    }

    mutating func reset(keepingChanges: Bool = false) {
        generation += 1
        current = nil
        finish()
        if !keepingChanges { refreshPending = false }
    }

    func submit(_ photo: Data, newQuestion: Bool) throws -> HomeworkAction {
        guard let current else { throw HomeworkError.stale }
        let task = newQuestion ? nil : current.taskID
        return .submit(photo, task: task ?? UUID().uuidString.lowercased(),
                       request: UUID().uuidString.lowercased(), base: current.ref)
    }
}

final class HomeworkTransport: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
                    completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }

    static func open() -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.connectionProxyDictionary = [:]
        config.urlCache = nil
        config.httpCookieStorage = nil
        config.timeoutIntervalForResource = 25
        return URLSession(configuration: config, delegate: HomeworkTransport(), delegateQueue: nil)
    }

    static func result(data: Data?, response: URLResponse?, error: Error?) throws -> HomeworkResult {
        guard error == nil, let reply = response as? HTTPURLResponse else { throw HomeworkError.uncertain }
        switch reply.statusCode {
        case 200, 201, 202: return try HomeworkResult.parse(data ?? Data())
        case 401, 403, 404: throw HomeworkError.unavailable
        case 409: throw HomeworkError.stale
        case 413: throw HomeworkError.tooLarge
        case 429: throw HomeworkError.busy
        default: throw HomeworkError.uncertain
        }
    }
}
