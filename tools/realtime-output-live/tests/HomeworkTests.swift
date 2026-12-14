import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

@main struct HomeworkTests {
    static var checks = 0
    static func check(_ condition: Bool, _ name: String) {
        if !condition { print("FAIL \(name)"); exit(1) }
        checks += 1
    }
    static func main() throws {
        let endpoint = URL(string: "ws://127.0.0.1:18040/live")!
        let session = String(repeating: "1", count: 32)
        let id = "dev_" + String(repeating: "2", count: 32)
        let task = UUID().uuidString.lowercased()
        let request = UUID().uuidString.lowercased()
        let connection = HomeworkEndpoint(url: endpoint, device: id, credential: "synthetic", session: session)!
        for other in ["ws://example.org:18040/live", "ws://user@127.0.0.1:18040/live",
                      "ws://127.0.0.1:18040/live?a=b", "ws://127.0.0.1:18040/other"] {
            check(HomeworkEndpoint(url: URL(string: other)!, device: id, credential: "synthetic", session: session) == nil, "restricted endpoint \(other)")
        }
        let get = try connection.request(.read)
        check(get.httpMethod == "GET" && get.url?.absoluteString == "http://127.0.0.1:18040/homework" && get.httpBody == nil, "read only")
        check(get.value(forHTTPHeaderField: "Authorization") == "Bearer synthetic", "device credential")
        check(get.value(forHTTPHeaderField: "X-Device-ID") == id && get.value(forHTTPHeaderField: "X-Session-ID") == session, "active scope")
        let bytes = Data([255,216,255,217])
        let first = try connection.request(.submit(bytes, task: task, request: request, base: nil))
        check(first.httpBody == bytes && first.httpMethod == "POST" && first.value(forHTTPHeaderField: "Content-Type") == "image/jpeg", "image body")
        check(first.value(forHTTPHeaderField: "X-Homework-Task") == task && first.value(forHTTPHeaderField: "X-Homework-Request") == request, "submission identity")
        check(first.value(forHTTPHeaderField: "X-Homework-Base") == nil, "initial base")
        for bad in [Data(), Data(repeating: 0, count: 8*1024*1024+1)] {
            check((try? connection.request(.submit(bad, task: task, request: request, base: nil))) == nil, "body limit \(bad.count)")
        }
        for command: HomeworkAction in [.submit(bytes, task: task, request: request, base: "ab_z"), .cancel("ab_z"), .clear("ab_z")] {
            let r = try connection.request(command)
            check(r.value(forHTTPHeaderField: "X-Homework-Base") == "ab_z", "compare current")
        }
        let cancel = try connection.request(.cancel("ab_z"))
        let clear = try connection.request(.clear("ab_z"))
        check(cancel.httpMethod == "POST" && cancel.url?.path == "/homework/cancel" && cancel.httpBody == nil, "cancel")
        check(clear.httpMethod == "DELETE" && clear.url?.path == "/homework", "clear")
        func response(_ status: String, ref: String = "v2", verdict: String = "", hint: String = "", clarification: String = "") -> Data {
            try! JSONSerialization.data(withJSONObject: ["status": status, "ref":ref, "task_id":task, "request_id":request, "version":2, "verdict":verdict, "hint":hint, "clarification":clarification])
        }
        let empty = try HomeworkResult.parse(Data(#"{"status":"empty"}"#.utf8))
        check(empty.status == .empty && empty.ref == nil, "no current task")
        let pending = try HomeworkResult.parse(response("pending"))
        check(pending.poll && pending.taskID == task && pending.version == 2, "pending")
        for status in ["failed", "unknown", "canceled"] {
            let result = try HomeworkResult.parse(response(status))
            check(!result.poll && !result.message.isEmpty, "\(status) never retries")
        }
        for verdict in ["correct","incorrect","partial","unanswered"] {
            let result = try HomeworkResult.parse(response("ready", verdict: verdict, hint: "先想一想"))
            check(!result.poll && result.message.contains("先想一想"), "show hint \(verdict)")
        }
        let retake = try HomeworkResult.parse(response("retake", verdict: "insufficient", clarification: "请拍清组数"))
        check(retake.message.contains("请拍清组数") && !retake.poll, "ask for retake")
        for bad in [response("unsupported"), response("ready"), response("pending",ref:"v2\ninvalid"),
                    response("ready",verdict:"wrong",hint:"不确定"), response("ready",verdict:"correct"),
                    response("retake",verdict:"correct",clarification:"重拍"), response("retake",verdict:"insufficient"),
                    response("empty"), response("pending",ref:String(repeating:"a",count:2049)),
                    response("pending") + Data(repeating:32,count:16384), Data(#"{"status":"pending"}"#.utf8)] {
            check((try? HomeworkResult.parse(bad)) == nil, "invalid response")
        }
        var flow = HomeworkFlow()
        let initial = flow.begin()
        let latest = flow.begin()
        check(!flow.receive(pending, for: initial) && flow.current == nil, "late response")
        check(flow.receive(pending, for: latest) && flow.current?.ref == "v2", "current response")
        let recheck = try connection.request(flow.submit(bytes, newQuestion: false))
        let different = try connection.request(flow.submit(bytes, newQuestion: true))
        check(recheck.value(forHTTPHeaderField: "X-Homework-Task") == task, "revise same task")
        check(different.value(forHTTPHeaderField: "X-Homework-Task") != task, "separate next task")
        check(different.value(forHTTPHeaderField: "X-Homework-Base") == "v2", "replace by version")
        check(different.value(forHTTPHeaderField: "X-Homework-Request") != recheck.value(forHTTPHeaderField: "X-Homework-Request"), "distinct requests")
        let pendingRead = flow.begin()
        flow.reset()
        check(!flow.receive(pending, for: pendingRead) && flow.current == nil, "disconnected")
        check((try? flow.submit(bytes, newQuestion: true)) == nil, "read before write")
        let incoming = flow.begin()
        for action: HomeworkAction in [
            .submit(bytes, task: task, request: "unrelated", base: nil),
            .submit(bytes, task: "unrelated", request: request, base: nil),
            .clear("v2"), .cancel("v2")
        ] {
            check(!flow.receive(pending, for: incoming, action: action) && flow.current == nil, "wrong receipt")
        }
        let expected = HomeworkAction.submit(bytes, task: task, request: request, base: nil)
        check(flow.receive(pending, for: incoming, action: expected), "submission matched")
        let canceled = try HomeworkResult.parse(response("canceled"))
        check(!flow.receive(canceled, for: incoming, action: .cancel("old")), "old cancel receipt")
        check(flow.receive(canceled, for: incoming, action: .cancel("v2")), "cancel matched")
        check(flow.receive(empty, for: incoming, action: .clear("v2")), "clear matched")

        for active in [true, false] {
            let event = HomeworkEvent(status: "homework_changed", active: active)
            let changed = if case .changed? = event { true } else { false }
            check(changed, "change works during playback and silence")
        }
        let idle = HomeworkEvent(status: "homework_idle", active: false)
        let restore = if case .idle? = idle { true } else { false }
        check(restore, "restore conversation when silent")
        check(HomeworkEvent(status: "homework_idle", active: true) == nil, "don't interrupt playback or drain")
        check(HomeworkEvent(status: "thinking", active: false) == nil, "leave unrelated status alone")

        check(flow.nextRead(hasDraft: false) == .none, "no polling after clear")
        check(flow.nextRead(changed: true, hasDraft: false) == .now, "refresh even without polling")
        let read = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "do not interrupt GET")
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "coalesce while GET in flight")
        check(flow.receive(pending, for: read), "let first GET finish")
        check(flow.nextRead(hasDraft: false) == .now, "refresh before ordinary poll")
        let refresh = flow.begin()
        check(flow.receive(canceled, for: refresh), "read voice cancellation")
        check(!flow.receive(pending, for: read) && flow.current?.status == .canceled, "late GET cannot undo cancellation")
        check(flow.nextRead(hasDraft: false) == .none, "coalesced changes consumed once")

        _ = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "wait for picker and preparation")
        flow.finish()
        check(flow.nextRead(hasDraft: true) == .none, "wait for preview decision")
        check(flow.nextRead(changed: true, hasDraft: true) == .none && flow.current?.ref == "v2", "keep original draft base")
        let upload = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "wait for upload")
        check(flow.receive(pending, for: upload, action: expected), "accept upload receipt")
        check(flow.nextRead(hasDraft: false) == .now, "read after upload")
        let followUp = flow.begin()
        check(flow.receive(pending, for: followUp) && flow.nextRead(hasDraft: false) == .poll, "resume normal polling")
        check(flow.nextRead(changed: true, hasDraft: true) == .none, "pause polling for draft")
        check(flow.nextRead(hasDraft: false) == .now, "read after discarding draft")

        let canceling = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "wait for cancel")
        check(flow.receive(canceled, for: canceling, action: .cancel("v2")), "accept cancel receipt")
        check(flow.nextRead(hasDraft: false) == .now, "read after cancel")
        _ = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "wait for delete confirmation")
        flow.finish()
        check(flow.nextRead(hasDraft: false) == .now, "read after keeping task")
        let clearing = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "wait for clear")
        flow.reset(keepingChanges: true)
        check(flow.current == nil && !flow.receive(empty, for: clearing), "failed action invalidates old state")
        check(flow.nextRead(hasDraft: false) == .now, "still read after failed action")
        _ = flow.begin()
        flow.reset(keepingChanges: true)
        check(flow.nextRead(hasDraft: false) == .none, "no retry loop after failed refresh")
        let oldSession = flow.begin()
        check(flow.nextRead(changed: true, hasDraft: false) == .none, "old connection has a deferred read")
        flow.reset()
        check(!flow.busy && !flow.receive(pending, for: oldSession) && flow.nextRead(hasDraft: false) == .none, "disconnect drops deferred read")

        for (code, expected): (Int, HomeworkError) in [(401, .unavailable), (403, .unavailable),
                (409, .stale), (413, .tooLarge), (429, .busy), (503, .uncertain)] {
            let response = HTTPURLResponse(url: endpoint, statusCode: code, httpVersion: nil, headerFields: nil)
            var rejected: HomeworkError?
            do { _ = try HomeworkTransport.result(data: Data(#"{"status":"empty"}"#.utf8), response: response, error: nil) }
            catch let error as HomeworkError { rejected = error }
            check(rejected == expected, "error rejected \(code)")
        }
        let transport = HomeworkTransport.open()
        let example = transport.dataTask(with: get)
        let redirect = HTTPURLResponse(url: endpoint, statusCode: 307, httpVersion: nil, headerFields: nil)!
        var declined = false
        (transport.delegate as? HomeworkTransport)?.urlSession(transport, task: example,
                willPerformHTTPRedirection: redirect, newRequest: get) { declined = $0 == nil }
        check(declined, "no redirect")
        transport.invalidateAndCancel()
        print("PASS \(checks) checks")
    }
}
