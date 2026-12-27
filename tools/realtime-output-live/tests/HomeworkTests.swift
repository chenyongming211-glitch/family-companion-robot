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
        func withFields(_ data: Data, _ fields: [String: Any]) throws -> Data {
            let object = try JSONSerialization.jsonObject(with: data) as! [String: Any]
            return try JSONSerialization.data(withJSONObject: object.merging(fields) { _, value in value })
        }
        let both: [String: Any] = ["answer_source": "oral", "oral_condition": true]
        let readyData = response("ready", verdict: "correct", hint: "先想一想")
        let retakeData = response("retake", verdict: "insufficient", clarification: "请拍清组数")
        for (fields, source): ([String: Any], String) in [
            ([:], "照片上的答案"), (["answer_source": "oral"], "你说的答案"),
            (["oral_condition": true], "你补充的条件和照片上的答案"), (both, "你说的条件和答案")
        ] {
            let checking = try HomeworkResult.parse(withFields(response("pending"), fields))
            let ready = try HomeworkResult.parse(withFields(readyData, fields))
            let incomplete = try HomeworkResult.parse(withFields(retakeData, fields))
            let material = fields["answer_source"] == nil
                ? (fields["oral_condition"] == nil ? "题图" : "题图和你补充的条件") : source
            var stored = fields
            stored["photo_id"] = String(repeating: "a", count: 32)
            let unknown = try HomeworkResult.parse(withFields(response("unknown"), stored))
            check(!unknown.poll && unknown.message == "检查结果未确认（\(material)）。没有自动重试。", "unresolved \(material)")
            let failed = try HomeworkResult.parse(withFields(response("failed"), stored))
            check(!failed.poll && failed.message == "没能完成检查（\(material)）。题图还在，没有自动重试。", "failed \(material)")
            stored["voice_retry"] = true
            let retry = try HomeworkResult.parse(withFields(response("failed"), stored))
            check(!retry.poll && retry.message == failed.message + "可以说“请按刚才的材料再检查一次”。",
                  "offer voice retry on retained material \(material)")
            let stillUnknown = try HomeworkResult.parse(withFields(response("unknown"), stored))
            check(stillUnknown.message == unknown.message, "never prompt for an uncertain result")
            for disabled: Any in [false, "true", 1, NSNull()] {
                stored["voice_retry"] = disabled
                let noRetry = try HomeworkResult.parse(withFields(response("failed"), stored))
                check(noRetry.message == failed.message, "only an explicit boolean enables voice retry")
            }
            let blank = try withFields(response("ready", verdict: "unanswered", hint: "先画几个圈？"), fields)
            if fields["answer_source"] == nil {
                let result = try HomeworkResult.parse(blank)
                check(result.message == "作答区是空白，先想一想（\(material)）\n先画几个圈？", "blank \(material)")
            } else {
                check((try? HomeworkResult.parse(blank)) == nil, "oral answer cannot be blank")
            }
            check(checking.message == "正在检查\(material)。你可以继续聊天。", "checking \(material)")
            check(ready.message == "做对了（\(source)）\n先想一想", "ready \(source)")
            check(incomplete.message == "需要补充信息（\(material)）\n请拍清组数", "retake \(source)")
        }
        for (status, wording) in [("canceled", "已取消"), ("failed", "没能完成"), ("unknown", "未确认")] {
            let ended = try HomeworkResult.parse(withFields(response(status), both))
            check(!ended.poll && ended.message.contains(wording) && !ended.message.contains("正在检查"), "ended \(status)")
        }
        for fields: [String: Any] in [
            ["answer_source": "other"], ["answer_source": true], ["answer_source": NSNull()],
            ["oral_condition": "true"], ["oral_condition": 1], ["oral_condition": NSNull()]
        ] {
            let data = try withFields(readyData, fields)
            check((try? HomeworkResult.parse(data)) == nil, "invalid source \(fields)")
        }
        for fields: [String: Any] in [["answer_source": "oral"], ["oral_condition": true]] {
            let emptyWithSource = try withFields(Data(#"{"status":"empty"}"#.utf8), fields)
            check((try? HomeworkResult.parse(emptyWithSource)) == nil, "empty result cannot claim oral work")
        }
        for bad in [response("unsupported"), response("ready"), response("pending",ref:"v2\ninvalid"),
                    response("ready",verdict:"wrong",hint:"不确定"), response("ready",verdict:"correct"),
                    response("retake",verdict:"correct",clarification:"重拍"), response("retake",verdict:"insufficient"),
                    response("empty"), response("pending",ref:String(repeating:"a",count:2049)),
                    response("pending") + Data(repeating:32,count:16384), Data(#"{"status":"pending"}"#.utf8)] {
            check((try? HomeworkResult.parse(bad)) == nil, "invalid response")
        }
        // A response must give either a usable hint or a request for more information.
        let noTask = Data(#"{"status":"empty"}"#.utf8)
        let inconsistent: [(String, Data)] = try [
            ("ready with question", withFields(readyData, ["clarification": "请补拍右侧"])),
            ("oral with question", withFields(readyData, ["answer_source": "oral", "clarification": "请确认数字"])),
            ("retake with hint", withFields(retakeData, ["hint": "做对了"])),
            ("blank hint", withFields(readyData, ["hint": " 　\n"])),
            ("blank question", withFields(retakeData, ["clarification": "\t　"])),
            ("null question", withFields(readyData, ["clarification": NSNull()])),
            ("null hint", withFields(retakeData, ["hint": NSNull()])),
            ("empty with extra field", withFields(noTask, ["unexpected": "present"])),
            ("empty with verdict", withFields(noTask, ["verdict": "correct"])),
            ("empty with photo", withFields(noTask, ["photo_id": String(repeating: "a", count: 32)])),
            ("empty with request", withFields(noTask, ["request_id": request])),
            ("empty with null ref", withFields(noTask, ["ref": NSNull()]))
        ]
        let wronglyAccepted = inconsistent.compactMap { name, data in
            (try? HomeworkResult.parse(data)) == nil ? nil : name
        }
        check(wronglyAccepted.isEmpty, "contradictory homework receipts: \(wronglyAccepted)")
        var unreadable: [String] = []
        for (body, field) in [(readyData, "hint"), (retakeData, "clarification")] {
            let text = " 先看第一行\n𝑥² ≥ 3 × 4　"
            let valid = try HomeworkResult.parse(withFields(body, [field: text]))
            check(valid.message.hasSuffix("\n" + text), "preserve graded receipt text \(field)")
            // Inject JSON escapes directly because Swift strings cannot hold lone surrogates.
            let template = try withFields(body, [field: "TEXT"])
            for (kind, raw) in [("replacement", "检查\u{FFFD}个位"), ("control", #" \u0000\n"#),
                                ("format", "　\u{200B}\u{2060}"), ("high", #"检查\uD835"#), ("low", #"\uDC65个位"#)] {
                let json = String(decoding: template, as: UTF8.self).replacingOccurrences(of: "TEXT", with: raw)
                if (try? HomeworkResult.parse(Data(json.utf8))) != nil { unreadable.append("\(field) \(kind)") }
            }
        }
        check(unreadable.isEmpty, "unreadable graded receipt text: \(unreadable)")
        let marker = String(repeating: "a3", count: 16)
        let submitted = try HomeworkResult.parse(withFields(readyData, ["photo_id": marker]))
        let previewUpload = HomeworkAction.submit(bytes, task: task, request: request, base: nil)
        check(submitted.keepsPreview(from: empty, action: previewUpload), "accepted upload binds the local preview")
        check(pending.keepsPreview(from: pending, action: .read), "same version from legacy service")
        check(!pending.keepsPreview(from: nil, action: .read), "reconnecting never obtains an image")
        check(!empty.keepsPreview(from: submitted, action: .clear("v2")), "clear drops preview")
        for fields: [String: Any] in [[:], ["answer_source": "oral"], ["oral_condition": true], both] {
            let revision = try withFields(response("pending", ref: "v3"),
                ["version": 3, "request_id": UUID().uuidString.lowercased(), "photo_id": marker])
            let updated = try HomeworkResult.parse(withFields(revision, fields))
            check(updated.keepsPreview(from: submitted, action: .read), "same image across revision \(fields)")
        }
        let other = try withFields(response("pending", ref: "v4"), ["version": 4])
        for fields: [String: Any] in [[:], ["photo_id": String(repeating: "b", count: 32)],
                ["photo_id": marker, "task_id": UUID().uuidString.lowercased()]] {
            let replacement = try HomeworkResult.parse(withFields(other, fields))
            check(!replacement.keepsPreview(from: submitted, action: .read), "new or unverified photo")
        }
        for invalid: Any in ["", "a3", String(repeating: "g", count: 32), NSNull(), 42] {
            let old = try HomeworkResult.parse(withFields(readyData, ["photo_id": invalid]))
            let next = try HomeworkResult.parse(withFields(other, ["photo_id": invalid]))
            check(!next.keepsPreview(from: old, action: .read), "invalid markers cannot bind two revisions")
        }
        let noMarker = try HomeworkResult.parse(other)
        check(!noMarker.keepsPreview(from: pending, action: .read), "two missing markers do not match")
        let cancelReceipt = try HomeworkResult.parse(response("canceled"))
        let canceledRead = try HomeworkResult.parse(withFields(response("canceled"), ["photo_id": marker]))
        check(cancelReceipt.keepsPreview(from: submitted, action: .cancel("v2")), "cancel is not a deletion")
        var cancelFlow = HomeworkFlow()
        let beforeCancel = cancelFlow.begin()
        check(cancelFlow.receive(submitted, for: beforeCancel), "original preview before cancel")
        let cancelToken = cancelFlow.begin()
        check(cancelFlow.receive(cancelReceipt, for: cancelToken, action: .cancel("v2")), "matching cancel receipt")
        check(canceledRead.keepsPreview(from: cancelFlow.current, action: .read), "refresh after cancellation")
        let otherCancel = try HomeworkResult.parse(withFields(response("canceled"), ["photo_id": String(repeating: "b", count: 32)]))
        check(!otherCancel.keepsPreview(from: cancelFlow.current, action: .read), "conflicting marker after cancellation")
        check(!cancelReceipt.keepsPreview(from: cancelFlow.current, action: .read), "refresh cannot omit the known marker")
        let malformedCancel = try HomeworkResult.parse(withFields(response("canceled"), ["photo_id": NSNull()]))
        check(!malformedCancel.keepsPreview(from: submitted, action: .read), "invalid marker is not a markerless cancel")
        check(!cancelReceipt.keepsPreview(from: noMarker, action: .read), "cancellation cannot carry another version")
        let failedRead = try HomeworkResult.parse(response("failed"))
        check(!failedRead.keepsPreview(from: submitted, action: .read), "missing photo after failure clears preview")
        check(!failedRead.keepsPreview(from: cancelReceipt, action: .read), "missing photo after cancel clears preview")
        let providerFailure = try HomeworkResult.parse(withFields(response("failed"), ["photo_id": marker]))
        check(providerFailure.message.contains("题图还在") && providerFailure.message.contains("没有自动重试")
              && !providerFailure.message.contains("重新选图"), "analysis failed without losing the photo")
        for invalid: Any in [NSNull(), "bad", String(repeating: "g", count: 32)] {
            let unverified = try HomeworkResult.parse(withFields(response("failed"), ["photo_id": invalid]))
            check(unverified.message == failedRead.message, "bad marker cannot imply a stored photo")
        }
        let lostRetry = try HomeworkResult.parse(withFields(response("failed"), ["voice_retry": true]))
        check(lostRetry.message == failedRead.message, "missing photo cannot offer voice retry")
        check(failedRead.message.contains("无法确认题图") && failedRead.message.contains("重新选图"), "ask for missing photo")
        check(providerFailure.keepsPreview(from: submitted, action: .read), "failed analysis can still have an image")
        check(!pending.keepsPreview(from: submitted, action: .read), "missing marker outside cancellation")
        let conflicting = try HomeworkResult.parse(withFields(readyData, ["photo_id": String(repeating: "b", count: 32)]))
        check(!conflicting.keepsPreview(from: submitted, action: .read), "conflicting marker even on same version")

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
        // A new upload has no oral material, even if its IDs match. Only a
        // subsequent read can show a spoken revision of that photo.
        for fields: [String: Any] in [["answer_source": "oral"], ["oral_condition": true], both] {
            for body in [response("pending"), readyData] {
                var panel = HomeworkFlow()
                let uploadToken = panel.begin()
                let reply = try HomeworkResult.parse(withFields(body, fields))
                check(!panel.receive(reply, for: uploadToken, action: expected) &&
                      panel.current == nil && !panel.hasPreview, "photo POST cannot claim \(fields)")
                check(!panel.failed(.uncertain, action: expected) && panel.nextRead() == .none,
                      "source mismatch must not retry the upload")
                let next = try HomeworkResult.parse(withFields(body, fields.merging(
                    ["version": 3, "ref": "oral", "request_id": UUID().uuidString.lowercased()]
                ) { _, value in value }))
                let readToken = panel.begin()
                check(panel.receive(next, for: readToken) && panel.current?.ref == "oral",
                      "a read can report an oral revision")
            }
        }
        let photoOnly = try HomeworkResult.parse(withFields(readyData, ["oral_condition": false]))
        var clean = HomeworkFlow()
        let cleanToken = clean.begin()
        check(clean.receive(photoOnly, for: cleanToken, action: expected) && clean.restorablePhoto == bytes,
              "false oral flag still confirms the photo")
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

        // A missing-photo GET includes the recovery identifiers, not the
        // result fields filled with empty strings by response() above.
        let missingRead = try HomeworkResult.parse(JSONSerialization.data(withJSONObject:
            ["status": "failed", "ref": "v2", "task_id": task, "request_id": request, "version": 2]))
        let spokenResult = try HomeworkResult.parse(withFields(
            response("ready", ref: "v3", verdict: "incorrect", hint: "检查个位"),
            ["version": 3, "answer_source": "oral", "photo_id": marker]))
        // Canceling a selection should reveal only the last verified upload.
        let alternate = Data([255,216,1,255,217])
        var original = HomeworkFlow()
        let submittedToken = original.begin()
        check(original.receive(submitted, for: submittedToken, action: previewUpload) &&
              original.restorablePhoto == bytes, "remember the confirmed upload")
        for changing in [false, true] {
            var panel = original
            panel.prepareDraft(alternate, newQuestion: changing)
            check(panel.hasPreview && panel.restorablePhoto == nil, "do not cover the new draft")
            panel.discardDraft()
            check(panel.hasPreview && panel.restorablePhoto == bytes && panel.confirmDraft() == nil && panel.checkTitle == nil,
                  "cancel restores the submitted image without enabling another upload")
            panel.prepareDraft(alternate, newQuestion: changing)
            _ = panel.begin()
            _ = panel.finishPicker(accepted: true, newQuestion: false)
            check(panel.restorablePhoto == nil, "do not restore while preparing a replacement")
            panel.finish()
            check(panel.restorablePhoto == bytes && panel.confirmDraft() == nil, "failed reselect restores only the original")
        }

        var deferred = original
        deferred.prepareDraft(alternate, newQuestion: false)
        _ = deferred.nextRead(changed: true)
        deferred.discardDraft()
        check(deferred.restorablePhoto == nil, "hide old photo until pending voice change is checked")
        check(deferred.nextRead() == .now, "discard asks only for progress after a voice change")
        let verifyToken = deferred.begin()
        check(deferred.restorablePhoto == nil, "no flash during voice refresh")
        check(deferred.receive(spokenResult, for: verifyToken) && deferred.restorablePhoto == bytes,
              "same photo oral revision restores original after refresh")
        for update in [spokenResult, empty, missingRead, conflicting] {
            var panel = original
            panel.prepareDraft(alternate, newQuestion: false)
            let read = panel.begin()
            check(panel.receive(update, for: read) && panel.draft?.photo == alternate && panel.restorablePhoto == nil,
                  "read leaves local draft in front")
            panel.discardDraft()
            check(panel.restorablePhoto == (update.ref == spokenResult.ref ? bytes : nil),
                  "check original identity even behind the draft")
        }

        var afterSpeech = deferred
        afterSpeech.prepareDraft(alternate, newQuestion: false)
        guard let retakeAction = afterSpeech.confirmDraft(),
              case let .submit(_, _, retakeID, base) = retakeAction, base == spokenResult.ref else {
            throw HomeworkError.invalid
        }
        let staleSource = try HomeworkResult.parse(withFields(readyData, [
            "request_id": retakeID, "version": 4, "ref": "v4",
            "photo_id": String(repeating: "b", count: 32), "answer_source": "oral",
        ]))
        let sendingRetake = afterSpeech.begin()
        check(!afterSpeech.receive(staleSource, for: sendingRetake, action: retakeAction),
              "retake POST cannot carry an old oral answer")
        check(!afterSpeech.failed(.uncertain, action: retakeAction) && afterSpeech.current == nil &&
              !afterSpeech.hasPreview && afterSpeech.nextRead() == .none, "clear both photos after uncertain retake")

        var replacing = original
        replacing.prepareDraft(alternate, newQuestion: false)
        guard let replacementAction = replacing.confirmDraft(),
              case let .submit(_, _, nextID, _) = replacementAction else { throw HomeworkError.invalid }
        let nextReceipt = try HomeworkResult.parse(withFields(other,
            ["request_id": nextID, "photo_id": String(repeating: "b", count: 32)]))
        let sendingPhoto = replacing.begin()
        check(replacing.receive(nextReceipt, for: sendingPhoto, action: replacementAction) &&
              replacing.restorablePhoto == alternate, "a successful upload replaces the saved original")
        let staleRead = replacing.begin()
        replacing.reset()
        check(!replacing.hasPreview && replacing.restorablePhoto == nil, "release photo immediately on disconnect")
        let newSession = replacing.begin()
        check(!replacing.receive(nextReceipt, for: staleRead, action: replacementAction) &&
              replacing.receive(nextReceipt, for: newSession) && replacing.restorablePhoto == nil,
              "neither a late callback nor a reconnect can bring a photo back")
        var failedLookup = original
        failedLookup.prepareDraft(alternate, newQuestion: false)
        _ = failedLookup.begin()
        _ = failedLookup.failed(.uncertain, action: .read)
        failedLookup.discardDraft()
        _ = failedLookup.nextRead()
        let recovered = failedLookup.begin()
        check(failedLookup.receive(submitted, for: recovered) && failedLookup.restorablePhoto == nil,
              "a failed refresh drops the saved photo")
        var neverUploaded = HomeworkFlow()
        let lookup = neverUploaded.begin()
        check(neverUploaded.receive(submitted, for: lookup), "read existing task without its local photo")
        neverUploaded.prepareDraft(alternate, newQuestion: false)
        neverUploaded.discardDraft()
        check(!neverUploaded.hasPreview && neverUploaded.restorablePhoto == nil, "an unsubmitted photo is never restored")

        for old in [submitted, retake] {
            var panel = HomeworkFlow()
            let initial = panel.begin()
            check(panel.receive(old, for: initial) && panel.message == old.message, "original result visible")
            let inFlight = panel.begin()
            check(panel.actionMessage(.read) == "正在同步检查进度…", "refresh hides previous verdict")
            check(panel.nextRead(changed: true) == .none && panel.nextRead(changed: true) == .none,
                  "coalesce spoken changes during refresh")
            check(panel.receive(old, for: inFlight), "accept receipt before refresh")
            check(panel.message?.contains("进度") == true, "invalidated receipt must not display an old verdict")
            check(panel.nextRead() == .now, "one immediate read for spoken change")
            let latest = panel.begin()
            check(panel.receive(spokenResult, for: latest) && panel.message == spokenResult.message &&
                  panel.nextRead() == .none, "only the latest spoken verdict is visible")
        }
        for withdrawn in [empty, missingRead] {
            var panel = HomeworkFlow()
            let start = panel.begin()
            check(panel.receive(submitted, for: start) && panel.nextRead() == .none, "finished check does not poll")
            guard case .changed? = HomeworkEvent(status: "homework_changed", active: false) else {
                throw HomeworkError.invalid
            }
            check(panel.nextRead(changed: true) == .now, "withdrawn homework wakes a finished panel")
            let refresh = panel.begin()
            check(panel.receive(withdrawn, for: refresh) && panel.nextRead() == .none, "only one refresh after withdrawal")
            check(!withdrawn.keepsPreview(from: submitted, action: .read) && panel.message == withdrawn.message &&
                  panel.current?.verdict == nil && panel.current?.hint == nil, "withdrawn panel drops preview and old result")
        }
        check(flow.nextRead() == .none, "no polling after clear")
        check(flow.nextRead(changed: true) == .now, "refresh even without polling")
        let read = flow.begin()
        check(flow.nextRead(changed: true) == .none, "do not interrupt GET")
        check(flow.nextRead(changed: true) == .none, "coalesce while GET in flight")
        check(flow.receive(pending, for: read), "let first GET finish")
        check(flow.nextRead() == .now, "refresh before ordinary poll")
        let refresh = flow.begin()
        check(flow.receive(canceled, for: refresh), "read voice cancellation")
        check(!flow.receive(pending, for: read) && flow.current?.status == .canceled, "late GET cannot undo cancellation")
        check(flow.nextRead() == .none, "coalesced changes consumed once")

        _ = flow.begin()
        check(flow.nextRead(changed: true) == .none, "wait for picker and preparation")
        flow.finish()
        flow.prepareDraft(bytes, newQuestion: false)
        check(flow.nextRead() == .none, "wait for preview decision")
        check(flow.nextRead(changed: true) == .none && flow.current?.ref == "v2", "keep original draft base")
        let upload = flow.begin()
        check(flow.nextRead(changed: true) == .none, "wait for upload")
        check(flow.receive(pending, for: upload, action: expected), "accept upload receipt")
        check(flow.nextRead() == .now, "read after upload")
        let followUp = flow.begin()
        check(flow.receive(pending, for: followUp) && flow.nextRead() == .poll, "resume normal polling")
        let ordinaryPoll = flow.begin()
        check(flow.actionMessage(.read) == pending.message, "ordinary poll keeps the progress source")
        check(flow.receive(pending, for: ordinaryPoll), "complete ordinary poll")
        flow.prepareDraft(bytes, newQuestion: false)
        check(flow.nextRead(changed: true) == .none, "pause polling for draft")
        check(flow.actionMessage(.read).contains("还没提交"), "draft verification never implies an upload")
        flow.discardDraft()
        check(flow.nextRead() == .now, "read after discarding draft")

        let canceling = flow.begin()
        check(flow.nextRead(changed: true) == .none, "wait for cancel")
        check(flow.receive(canceled, for: canceling, action: .cancel("v2")), "accept cancel receipt")
        check(flow.nextRead() == .now, "read after cancel")
        _ = flow.begin()
        check(flow.nextRead(changed: true) == .none, "wait for delete confirmation")
        check(flow.finishClear("v2", confirmed: false) == nil, "keeping a task never deletes it")
        check(flow.nextRead() == .now, "read after keeping task")
        _ = flow.begin()
        check(flow.nextRead(changed: true) == .none, "voice change while deciding whether to clear")
        let clearRefresh = try flow.finishClear("v2", confirmed: true).map(connection.request)
        check(clearRefresh?.httpMethod == "GET" && clearRefresh?.httpBody == nil && !flow.busy, "refresh instead of deleting a changed task")
        let synced = flow.begin()
        check(flow.receive(canceled, for: synced) && flow.nextRead() == .none, "a cancellation can keep the same ref")
        _ = flow.begin()
        check(flow.finishClear("v2", confirmed: false) == nil && !flow.busy, "cancel without a pending refresh")
        _ = flow.begin()
        let confirmedClear = try flow.finishClear("v2", confirmed: true).map(connection.request)
        check(confirmedClear?.httpMethod == "DELETE" && confirmedClear?.value(forHTTPHeaderField: "X-Homework-Base") == "v2",
              "a fresh decision can clear the displayed version")
        let clearing = flow.begin()
        check(flow.nextRead(changed: true) == .none, "wait for clear")
        flow.reset(keepingChanges: true)
        check(flow.current == nil && !flow.receive(empty, for: clearing), "failed action invalidates old state")
        check(flow.nextRead() == .now, "still read after failed action")
        _ = flow.begin()
        flow.reset(keepingChanges: true)
        check(flow.nextRead() == .none, "no retry loop after failed refresh")
        let oldSession = flow.begin()
        check(flow.nextRead(changed: true) == .none, "old connection has a deferred read")
        flow.reset()
        check(!flow.busy && !flow.receive(pending, for: oldSession) && flow.nextRead() == .none, "disconnect drops deferred read")

        for changing in [false, true] {
            var picker = HomeworkFlow()
            let initialRead = picker.begin()
            check(picker.receive(pending, for: initialRead), "load current question before selection")
            _ = picker.begin()
            let initialMode = picker.finishPicker(accepted: true, newQuestion: changing)
            check(initialMode == changing && picker.busy, "first selection uses the requested mode")
            picker.finish()
            picker.prepareDraft(bytes, newQuestion: changing)

            _ = picker.begin()
            check(picker.finishPicker(accepted: false, newQuestion: false) == nil, "cancel does not prepare an image")
            let kept = try picker.confirmDraft().map(connection.request)
            check(!picker.busy && kept?.httpBody == bytes, "canceling the picker preserves the visible draft")

            _ = picker.begin()
            let mode = picker.finishPicker(accepted: true, newQuestion: false)
            check(mode == changing && picker.busy, "replacement preserves change or revise mode")
            var failed = picker
            failed.finish() // New file could not be decoded. No new preview.
            let stale = try failed.confirmDraft().map(connection.request)
            check(stale == nil && failed.checkTitle == nil && failed.draft == nil, "failed replacement must not offer the previous photo")
            check(failed.current?.ref == "v2" && failed.nextRead() == .poll, "failed replacement resumes current task")
            var changed = picker
            check(changed.nextRead(changed: true) == .none, "voice change waits for image preparation")
            changed.finish()
            check(changed.nextRead() == .now && changed.confirmDraft() == nil, "refresh after failed replacement with voice update")

            let replacement = Data([255,216,1,255,217])
            picker.finish()
            picker.prepareDraft(replacement, newQuestion: mode!)
            let replaced = try picker.confirmDraft().map(connection.request)
            check(replaced?.httpBody == replacement && replaced?.value(forHTTPHeaderField: "X-Homework-Base") == "v2", "send only the new draft on confirmation")
            check((replaced?.value(forHTTPHeaderField: "X-Homework-Task") == task) == !changing, "replacement targets the chosen question")
        }

        // A draft may follow an oral edit, but not another photo uploaded
        // under the same task ID. Only a new click can confirm an edit.
        func selection(_ base: HomeworkResult, _ changing: Bool = false) throws -> HomeworkFlow {
            var f = HomeworkFlow()
            let token = f.begin()
            guard f.receive(base, for: token) else { throw HomeworkError.invalid }
            f.prepareDraft(bytes, newQuestion: changing)
            return f
        }
        let updatedPhoto = try HomeworkResult.parse(withFields(other, ["photo_id": String(repeating: "f", count: 32)]))
        let samePhoto = try HomeworkResult.parse(withFields(other, ["photo_id": marker]))
        let otherTask = try HomeworkResult.parse(withFields(other, ["photo_id": marker, "task_id": UUID().uuidString.lowercased()]))
        let canceledRevision = try HomeworkResult.parse(withFields(other, ["photo_id": marker, "status": "canceled"]))
        let reusedRef = try HomeworkResult.parse(withFields(readyData, ["photo_id": marker, "version": 3]))
        let sameVersion = try HomeworkResult.parse(withFields(readyData, ["photo_id": marker, "ref": "other"]))

        // Explicitly invalid markers must not act like an omitted legacy marker.
        var unsafeReceipts: [String] = []
        for bad: Any in [NSNull(), "", 42, "bad", String(repeating: "g", count: 32), marker.uppercased()] {
            let malformed = try HomeworkResult.parse(withFields(readyData, ["photo_id": bad]))
            var upload = try selection(empty)
            let sending = upload.begin()
            if upload.receive(malformed, for: sending, action: previewUpload) {
                unsafeReceipts.append("upload \(bad)")
            } else {
                check(upload.busy && upload.current?.status == .empty && upload.draft?.photo == bytes &&
                      upload.hasPreview, "reject bad upload before changing state")
                var discarded = upload
                discarded.discardDraft()
                check(!discarded.hasPreview, "no submitted preview behind rejected upload")
                _ = upload.failed(.uncertain, action: previewUpload)
                check(!upload.hasPreview && upload.current == nil, "unknown upload cannot restore a photo")
            }
            var local = original
            local.prepareDraft(alternate, newQuestion: false)
            let reading = local.begin()
            if local.receive(malformed, for: reading) {
                unsafeReceipts.append("read \(bad)")
            } else {
                check(local.busy && local.current?.keepsPreview(from: submitted, action: .read) == true &&
                      local.draft?.photo == alternate && local.hasPreview, "reject bad read before changing state")
                var discarded = local
                discarded.discardDraft()
                discarded.finish()
                check(discarded.restorablePhoto == bytes, "keep original until read failure is handled")
                _ = local.failed(.uncertain, action: .read)
                check(local.draft?.photo == alternate && local.confirmDraft() == nil &&
                      local.message?.contains("刷新") == true, "wait for a valid read without uploading")
                let retry = local.begin()
                check(local.receive(submitted, for: retry) && local.checkTitle == "再检查",
                      "manual refresh can verify the original and re-enable confirmation")
            }
        }
        let otherRequest = try HomeworkResult.parse(withFields(readyData,
            ["photo_id": marker, "request_id": UUID().uuidString.lowercased()]))
        let readyWithoutMarker = try HomeworkResult.parse(readyData)
        for (label, before, after) in [
            ("request changed", submitted, otherRequest), ("version changed", submitted, reusedRef),
            ("cancel reversed", canceledRead, submitted), ("missing became ready", failedRead, readyWithoutMarker),
            ("original lost", pending, failedRead)
        ] {
            for changing in [false, true] {
                var local = try selection(before, changing)
                let refresh = local.begin()
                check(local.receive(after, for: refresh), "show current status after \(label)")
                if local.checkTitle != nil || local.confirmDraft() != nil {
                    unsafeReceipts.append("draft \(label) \(changing)")
                }
            }
        }
        for (label, update) in [("request", otherRequest), ("version", reusedRef)] {
            var local = original
            local.prepareDraft(alternate, newQuestion: false)
            let refresh = local.begin()
            check(local.receive(update, for: refresh), "read changed \(label)")
            local.discardDraft()
            if local.restorablePhoto != nil { unsafeReceipts.append("preview \(label)") }
        }
        for (label, values): (String, [String: Any]) in [
            ("request", ["request_id": UUID().uuidString.lowercased()]),
            ("version", ["version": 3]), ("task", ["task_id": UUID().uuidString.lowercased()]),
            ("photo", ["photo_id": String(repeating: "b", count: 32)])
        ] {
            let wrong = try HomeworkResult.parse(withFields(response("canceled"), values))
            var local = original
            let token = local.begin()
            if local.receive(wrong, for: token, action: .cancel("v2")) || local.current?.status != .ready {
                unsafeReceipts.append("cancel \(label)")
            }
        }
        var markedCancel = original
        let stopToken = markedCancel.begin()
        check(markedCancel.receive(canceledRead, for: stopToken, action: .cancel("v2")) &&
              markedCancel.restorablePhoto == bytes, "matching marked cancellation retains the image")
        var firstMarker = HomeworkFlow()
        let oldToken = firstMarker.begin()
        check(firstMarker.receive(pending, for: oldToken), "load a legacy task before cancellation")
        let firstCancel = firstMarker.begin()
        check(firstMarker.receive(canceledRead, for: firstCancel, action: .cancel("v2")) &&
              canceledRead.keepsPreview(from: firstMarker.current, action: .read),
              "accept the first valid marker in a matching cancellation")
        check(unsafeReceipts.isEmpty, "unsafe receipts \(unsafeReceipts)")
        for (before, after) in [(pending, readyWithoutMarker), (failedRead, failedRead), (cancelReceipt, cancelReceipt)] {
            var local = try selection(before)
            let refresh = local.begin()
            check(local.receive(after, for: refresh) && local.checkTitle == "再检查",
                  "allow same legacy task or explicit replacement of a missing original")
        }

        for (label, update) in [("new photo", updatedPhoto), ("lost marker", noMarker), ("new task", otherTask),
                ("canceled revision", canceledRevision), ("canceled original", canceledRead), ("conflicting marker", conflicting),
                ("missing original", failedRead), ("reused ref", reusedRef), ("same version", sameVersion)] {
            var selected = try selection(submitted)
            let token = selected.begin()
            check(selected.receive(update, for: token) && selected.draft?.photo == bytes, "read while keeping local selection")
            check(selected.confirmDraft() == nil && selected.checkTitle == nil, "block draft after \(label)")
        }
        var legacy = try selection(pending)
        let legacyRead = legacy.begin()
        check(legacy.receive(noMarker, for: legacyRead) && legacy.confirmDraft() == nil, "no cross-version legacy match")
        var switching = try selection(submitted, true)
        let switched = switching.begin()
        check(switching.receive(samePhoto, for: switched) && switching.confirmDraft() == nil, "do not retarget change-question drafts")
        for original in [canceledRead, failedRead] {
            var fresh = try selection(original)
            check(fresh.confirmDraft() != nil, "fresh selection can replace a canceled or missing photo")
        }
        var afterCancel = try selection(canceledRead)
        let retryPhoto = try afterCancel.confirmDraft().map(connection.request)
        check(retryPhoto?.value(forHTTPHeaderField: "X-Homework-Base") == "canceled_v2", "new selection acknowledges cancellation")
        var conflict = try selection(submitted)
        let updateRead = conflict.begin()
        check(conflict.receive(samePhoto, for: updateRead), "read same photo change")
        guard let write = conflict.confirmDraft() else { throw HomeworkError.invalid }
        _ = conflict.begin()
        check(conflict.failed(.stale, action: write), "read after conflict")
        _ = conflict.begin()
        check(!conflict.failed(.uncertain, action: .read), "wait for manual refresh")
        let again = conflict.begin()
        check(conflict.receive(samePhoto, for: again) && conflict.confirmDraft() == nil, "conflict cannot replay unchanged version")
        var backwards = try selection(samePhoto)
        let older = backwards.begin()
        check(backwards.receive(submitted, for: older) && backwards.confirmDraft() == nil, "no draft rollback")

        let beforePicker = flow.begin()
        check(flow.receive(submitted, for: beforePicker), "start from photo")
        flow.prepareDraft(bytes, newQuestion: false)
        check(flow.nextRead(changed: true) == .none, "keep selected image until confirmation")
        let confirmation = try flow.confirmDraft().map(connection.request)
        check(confirmation?.httpMethod == "GET" && confirmation?.httpBody == nil, "refresh before uploading a changed draft")
        let verifying = flow.begin()
        check(flow.confirmDraft() == nil, "no second click during verification")
        let oral = try HomeworkResult.parse(withFields(response("pending", ref: "v3"),
                    ["version": 3, "photo_id": marker, "answer_source": "oral", "request_id": UUID().uuidString.lowercased()]))
        check(flow.receive(oral, for: verifying) && flow.draft?.photo == bytes, "preserve preview while reading oral update")
        check(flow.nextRead() == .none, "wait for explicit confirmation after refresh")
        check(flow.message == "题目状态已更新。新照片还没提交，确认后请点“再检查”。", "do not label draft as oral")
        let attempt = flow.confirmDraft()
        let post = try attempt.map(connection.request)
        check(post?.httpMethod == "POST" && post?.httpBody == bytes && post?.value(forHTTPHeaderField: "X-Homework-Base") == "v3"
              && post?.value(forHTTPHeaderField: "X-Homework-Task") == task, "explicit click submits same photo at verified base")

        // A new revision may also win after confirmation but before the upload reaches the server.
        _ = flow.begin()
        _ = flow.nextRead(changed: true)
        check(flow.failed(.stale, action: attempt!) && !flow.busy && flow.draft?.photo == bytes, "409 keeps draft and requests read")
        let reloading = flow.begin()
        let newer = try HomeworkResult.parse(withFields(readyData, ["ref": "v4", "version": 4, "photo_id": marker, "answer_source": "oral"]))
        check(flow.receive(newer, for: reloading) && flow.draft?.photo == bytes && flow.nextRead() == .none, "409 does not retry upload")
        check(flow.message?.contains("还没提交") == true && flow.message?.contains("做对了") == false, "draft hides old verdict")
        let final = flow.confirmDraft()
        let confirmed = try final.map(connection.request)
        check(confirmed?.value(forHTTPHeaderField: "X-Homework-Base") == "v4" && confirmed?.httpBody == bytes, "reconfirm at latest base")
        let accepted = try HomeworkResult.parse(withFields(response("pending", ref: "v5"),
                    ["version": 5, "request_id": confirmed!.value(forHTTPHeaderField: "X-Homework-Request")!]))
        let sending = flow.begin()
        check(flow.receive(accepted, for: sending, action: final!) && flow.draft == nil && flow.message == accepted.message,
              "matched receipt releases draft and shows photo progress")

        let replaced = try HomeworkResult.parse(withFields(readyData,
                ["ref": "other", "version": 6, "task_id": UUID().uuidString.lowercased()]))
        let reused = try HomeworkResult.parse(withFields(readyData, ["ref": "other", "version": 5]))
        for other in [empty, replaced, reused, newer] {
            var changed = flow
            changed.prepareDraft(bytes, newQuestion: false)
            let token = changed.begin()
            check(changed.receive(other, for: token) && changed.draft?.photo == bytes, "keep image when task disappears or changes")
            check(changed.checkTitle == nil && changed.confirmDraft() == nil && changed.message?.contains("取消选图") == true,
                  "never retarget draft to another task")
            changed.discardDraft()
            check(changed.message == other.message, "discard reveals latest result")
        }
        flow.prepareDraft(bytes, newQuestion: true)
        _ = flow.nextRead(changed: true)
        _ = flow.confirmDraft()
        let sync = flow.begin()
        check(flow.receive(accepted, for: sync) && flow.message?.contains("请点“检查”") == true, "preserve change-question choice")
        let replacement = try flow.confirmDraft().map(connection.request)
        check(replacement?.httpBody == bytes && replacement?.value(forHTTPHeaderField: "X-Homework-Task") != task,
              "change-question still creates a new task")
        _ = flow.begin()
        check(!flow.failed(.uncertain, action: .read) && flow.draft?.photo == bytes && flow.checkTitle == nil
              && flow.confirmDraft() == nil && flow.message?.contains("刷新") == true, "failed verification keeps image without enabling upload")
        var dropped = flow
        dropped.discardDraft()
        check(dropped.nextRead() == .now, "discard after failed refresh restores progress")
        let manualRefresh = flow.begin()
        check(flow.receive(accepted, for: manualRefresh) && flow.checkTitle == "检查", "manual read restores confirmation")
        for action: HomeworkAction in [attempt!, .read] {
            var revoked = flow
            _ = revoked.begin()
            check(!revoked.failed(.unavailable, action: action) && revoked.draft == nil && revoked.current == nil, "lost access clears draft")
        }
        var uncertain = flow
        _ = uncertain.begin()
        check(!uncertain.failed(.uncertain, action: attempt!) && uncertain.draft == nil, "unknown write is never offered for replay")
        let disconnecting = flow.begin()
        flow.reset()
        check(flow.draft == nil && !flow.receive(oral, for: disconnecting) && flow.confirmDraft() == nil, "disconnect drops prepared photo")
        flow.prepareDraft(bytes, newQuestion: false)
        check(flow.draft == nil, "no selection before authorized read")
        let fresh = flow.begin()
        check(flow.receive(empty, for: fresh), "fresh session with no task")
        flow.prepareDraft(bytes, newQuestion: false)
        let firstUpload = try flow.confirmDraft().map(connection.request)
        check(firstUpload?.httpBody == bytes && firstUpload?.value(forHTTPHeaderField: "X-Homework-Base") == nil,
              "unchanged draft needs just one confirmation")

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
