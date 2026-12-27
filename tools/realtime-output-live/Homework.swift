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
    private enum AnswerSource: String, Decodable { case oral }
    let status: Status
    let ref, taskID, requestID, verdict, hint, clarification: String?
    let version: Int?
    fileprivate var photoID: String?
    private let answerSource: AnswerSource?
    private let oralCondition: Bool
    private let voiceRetry: Bool
    private enum CodingKeys: String, CodingKey {
        case status, ref, verdict, hint, clarification, version
        case taskID = "task_id", requestID = "request_id", photoID = "photo_id"
        case answerSource = "answer_source", oralCondition = "oral_condition"
        case voiceRetry = "voice_retry"
    }

    init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        status = try fields.decode(Status.self, forKey: .status)
        ref = try fields.decodeIfPresent(String.self, forKey: .ref)
        taskID = try fields.decodeIfPresent(String.self, forKey: .taskID)
        requestID = try fields.decodeIfPresent(String.self, forKey: .requestID)
        version = try fields.decodeIfPresent(Int.self, forKey: .version)
        verdict = try fields.decodeIfPresent(String.self, forKey: .verdict)
        hint = try fields.decodeIfPresent(String.self, forKey: .hint)
        clarification = try fields.decodeIfPresent(String.self, forKey: .clarification)
        // Match the original photo across revisions for previews and pending drafts.
        photoID = fields.contains(.photoID) ? (try? fields.decode(String.self, forKey: .photoID)) ?? "" : nil
        // Missing fields mean a photo-only check. Malformed fields must not silently change the source.
        answerSource = fields.contains(.answerSource) ? try fields.decode(AnswerSource.self, forKey: .answerSource) : nil
        oralCondition = fields.contains(.oralCondition) ? try fields.decode(Bool.self, forKey: .oralCondition) : false
        voiceRetry = (try? fields.decode(Bool.self, forKey: .voiceRetry)) == true

        switch status {
        case .empty:
            // CodingKeys hides unknown fields. A clear receipt must contain only status.
            let receipt = try decoder.singleValueContainer().decode([String: String].self)
            guard receipt.count == 1 else { throw HomeworkError.invalid }
        case .ready:
            guard ["correct", "incorrect", "partial", "unanswered"].contains(verdict ?? ""),
                  !(verdict == "unanswered" && answerSource == .oral),
                  Self.readableAnalysisText(hint),
                  !fields.contains(.clarification) || clarification == "" else { throw HomeworkError.invalid }
        case .retake:
            guard verdict == "insufficient",
                  Self.readableAnalysisText(clarification),
                  !fields.contains(.hint) || hint == "" else { throw HomeworkError.invalid }
        default: break
        }
    }

    private static func readableAnalysisText(_ text: String?) -> Bool {
        guard let scalars = text?.unicodeScalars, !scalars.contains("\u{FFFD}") else { return false }
        return scalars.contains { scalar in
            let properties = scalar.properties
            return !properties.isWhitespace && properties.generalCategory != .control && properties.generalCategory != .format
        }
    }

    static func parse(_ data: Data) throws -> Self {
        guard data.count <= 16 << 10 else { throw HomeworkError.invalid }
        let value = try JSONDecoder().decode(Self.self, from: data)
        if value.status == .empty { return value }
        guard let ref = value.ref, (1...2048).contains(ref.utf8.count),
              ref.utf8.allSatisfy({ (48...57).contains($0) || (65...90).contains($0) ||
                                     (97...122).contains($0) || $0 == 45 || $0 == 95 }),
              UUID(uuidString: value.taskID ?? "") != nil,
              UUID(uuidString: value.requestID ?? "") != nil,
              (value.version ?? 0) > 0 else { throw HomeworkError.invalid }
        return value
    }

    fileprivate func sameRevision(as other: Self) -> Bool {
        ref == other.ref && taskID == other.taskID && requestID == other.requestID && version == other.version
    }

    fileprivate var isPhotoOnly: Bool { answerSource == nil && !oralCondition }
    fileprivate var missingPhoto: Bool { status == .failed && photoID == nil }

    // Called only after the flow has matched the receipt. An oral revision
    // changes the task ref, whereas a new upload also changes the photo ID.
    func keepsPreview(from previous: Self?, action: HomeworkAction) -> Bool {
        // Recovery for a missing or corrupt photo returns only a failed ref.
        if missingPhoto { return false }
        if case .submit = action { return true }
        guard let previous, ref != nil, taskID == previous.taskID else { return false }
        if ref == previous.ref && !sameRevision(as: previous) { return false }
        // Only the markerless cancel receipt itself may omit a known marker.
        if photoID == nil || previous.photoID == nil {
            if case .cancel = action, status == .canceled, photoID == nil { return ref == previous.ref }
            return ref == previous.ref && photoID == previous.photoID
        }
        return hasPhotoMarker && photoID == previous.photoID
    }

    fileprivate var hasPhotoMarker: Bool {
        guard let photoID else { return false }
        return photoID.utf8.count == 32 && photoID.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    var poll: Bool { status == .pending }
    private var source: String {
        if answerSource == .oral { return oralCondition ? "你说的条件和答案" : "你说的答案" }
        if status != .ready || verdict == "unanswered" {
            return oralCondition ? "题图和你补充的条件" : "题图"
        }
        return oralCondition ? "你补充的条件和照片上的答案" : "照片上的答案"
    }

    var message: String {
        switch status {
        case .empty: return "选一张只含一道题的照片，确认后再发送。"
        case .pending: return "正在检查\(source)。你可以继续聊天。"
        case .ready:
            let title = ["correct": "做对了", "incorrect": "再检查一下", "partial": "有一部分做对了", "unanswered": "作答区是空白，先想一想"]
            return (title[verdict ?? ""] ?? "提示") + "（\(source)）\n" + (hint ?? "")
        case .retake: return "需要补充信息（\(source)）\n" + (clarification ?? "")
        case .unknown: return "检查结果未确认（\(source)）。没有自动重试。"
        case .failed:
            guard hasPhotoMarker else { return "这次没能完成检查。无法确认题图，请重新选图。" }
            return "没能完成检查（\(source)）。题图还在，没有自动重试。" +
                (voiceRetry ? "可以说“请按刚才的材料再检查一次”。" : "")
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
    private(set) var draft: (photo: Data, newQuestion: Bool, base: HomeworkResult, rejected: Bool)?
    private var submittedPhoto: Data?
    private var refreshPending = false
    enum Read { case none, now, poll }

    var hasPreview: Bool { draft != nil || submittedPhoto != nil }

    var restorablePhoto: Data? {
        guard draft == nil, !busy, !refreshPending else { return nil }
        return submittedPhoto
    }

    // Cancel keeps the visible draft. Accepting a file retires it before
    // decoding starts, even if the new file cannot be previewed.
    mutating func finishPicker(accepted: Bool, newQuestion: Bool) -> Bool? {
        guard accepted else { finish(); return nil }
        let changing = draft?.newQuestion ?? newQuestion
        draft = nil
        return changing
    }

    mutating func prepareDraft(_ photo: Data, newQuestion: Bool) {
        guard let current else { return }
        draft = (photo, newQuestion, current, false)
    }

    mutating func discardDraft() {
        draft = nil
        if current == nil { refreshPending = true }
    }

    private var canConfirmDraft: Bool {
        guard let draft, let current, draft.base.taskID == current.taskID,
              (draft.base.status == .canceled) == (current.status == .canceled) else { return false }
        if draft.base.ref == current.ref {
            // Allow a fresh selection even when the original is missing.
            return !draft.rejected && current.sameRevision(as: draft.base) &&
                draft.base.photoID == current.photoID && draft.base.missingPhoto == current.missingPhoto
        }
        // A new upload can reuse the task ID. Only a verified edit of
        // the original photo can advance a pending revision draft.
        return !draft.newQuestion && current.status != .canceled &&
            (current.version ?? 0) > (draft.base.version ?? 0) &&
            current.keepsPreview(from: draft.base, action: .read)
    }

    var checkTitle: String? {
        guard canConfirmDraft, let draft, let current else { return nil }
        return draft.newQuestion || current.ref == nil ? "检查" : "再检查"
    }

    var message: String? {
        guard draft != nil else {
            if refreshPending || (busy && (current?.status == .ready || current?.status == .retake)) {
                return "正在同步检查进度…"
            }
            return current?.message
        }
        guard current != nil else { return "还没核对到最新题目。新照片还没提交，请点“刷新”。" }
        guard let checkTitle else { return "题目状态有变化。新照片还没提交，请取消选图后重选。" }
        return "题目状态已更新。新照片还没提交，确认后请点“\(checkTitle)”。"
    }

    func actionMessage(_ action: HomeworkAction) -> String {
        switch action {
        case .submit: return "正在提交题图…"
        case .cancel: return "正在取消检查…"
        case .clear: return "正在清除题目…"
        case .read where draft != nil: return "正在核对题目，新照片还没提交…"
        case .read: return message ?? "正在读取检查进度…"
        }
    }

    mutating func finishClear(_ ref: String, confirmed: Bool) -> HomeworkAction? {
        finish()
        guard confirmed else { return nil }
        // A voice cancellation can change the task without changing its ref.
        return nextRead() == .now ? .read : .clear(ref)
    }

    mutating func confirmDraft() -> HomeworkAction? {
        guard !busy, let draft, canConfirmDraft else { return nil }
        if refreshPending {
            refreshPending = false
            return .read
        }
        return try? submit(draft.photo, newQuestion: draft.newQuestion)
    }

    // Only a rejected upload (HTTP 409) asks for an immediate GET. If that
    // read fails, keep the image but require a successful manual refresh.
    mutating func failed(_ error: HomeworkError, action: HomeworkAction) -> Bool {
        let selected = draft
        reset(keepingChanges: error != .unavailable)
        guard let selected, error != .unavailable else { return false }
        let readNow: Bool
        switch action {
        case .submit where error == .stale: readNow = true
        case .read: readNow = false
        default: return false
        }
        draft = selected
        if readNow { draft?.rejected = true }
        refreshPending = false
        return readNow
    }

    // A voice change can invalidate even an in-flight GET. Finish the user's
    // operation first, then read once, without replaying any write.
    mutating func nextRead(changed: Bool = false) -> Read {
        if changed { refreshPending = true }
        guard !busy, draft == nil else { return .none }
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
        guard generation == token, result.photoID == nil || result.hasPhotoMarker else { return false }
        var accepted = result
        switch action {
        case .read: break
        case let .submit(photo, task, id, _):
            guard result.taskID == task, result.requestID == id, result.isPhotoOnly else { return false }
            submittedPhoto = photo
            draft = nil
        case let .cancel(base):
            guard result.status == .canceled, result.ref == base, let current, result.sameRevision(as: current),
                  result.photoID == nil || current.photoID == nil || result.photoID == current.photoID else { return false }
            // A ref-only cancellation must not erase the known marker for the next GET.
            accepted.photoID = result.photoID ?? current.photoID
        case .clear:
            guard result.status == .empty else { return false }
        }
        // A draft can hide the submitted photo while a read invalidates it.
        if !result.keepsPreview(from: current, action: action) { submittedPhoto = nil }
        current = accepted
        if canConfirmDraft {
            draft?.base = accepted
            draft?.rejected = false
        }
        finish()
        return true
    }

    mutating func reset(keepingChanges: Bool = false) {
        generation += 1
        current = nil
        draft = nil
        submittedPhoto = nil
        finish()
        if !keepingChanges { refreshPending = false }
    }

    func submit(_ photo: Data, newQuestion: Bool) throws -> HomeworkAction {
        guard let current else { throw HomeworkError.stale }
        let task = newQuestion ? nil : current.taskID
        let base = current.ref.map { current.status == .canceled ? "canceled_" + $0 : $0 }
        return .submit(photo, task: task ?? UUID().uuidString.lowercased(),
                       request: UUID().uuidString.lowercased(), base: base)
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
