import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

// Only TestSwiftHomeworkBridge supplies these generated identities and images.
@main struct HomeworkBridge {
    static func main() async {
        let endpoint = HomeworkEndpoint(url: URL(string: readLine()!)!, device: readLine()!,
                                        credential: readLine()!, session: readLine()!)!
        let original = Data(base64Encoded: readLine()!)!
        let revision = Data(base64Encoded: readLine()!)!
        let phase = readLine()!
        let expectedRef = readLine()!
        let network = HomeworkTransport.open()
        defer { network.invalidateAndCancel() }
        var flow = HomeworkFlow()

        func run(_ action: HomeworkAction) async throws -> HomeworkResult {
            let token = flow.begin()
            let (data, reply) = try await network.data(for: endpoint.request(action))
            let result = try HomeworkTransport.result(data: data, response: reply, error: nil)
            guard flow.receive(result, for: token, action: action) else { throw HomeworkError.invalid }
            guard let accepted = flow.current else { throw HomeworkError.invalid }
            return accepted
        }

        func checked() async throws -> HomeworkResult {
            while true {
                let current = try await run(.read)
                if !current.poll { return current }
                // The parent test enforces the deadline.
            }
        }

        var step = "read"
        do {
            let opening = try await run(.read)
            let first: HomeworkResult
            if phase == "resume" {
                step = "restore receipt without local photo"
                guard opening.ref == expectedRef, !flow.hasPreview, flow.restorablePhoto == nil,
                      flow.draft == nil else { throw HomeworkError.invalid }
                first = opening
            } else {
                guard phase == "full" || phase == "submit", opening.status == .empty else { throw HomeworkError.invalid }
                step = "submit and retry"
                let upload = try flow.submit(original, newQuestion: true)
                let accepted = try await run(upload)
                let replay = try await run(upload)
                first = try await checked()
                guard accepted.ref == replay.ref, replay.ref == first.ref else { throw HomeworkError.invalid }
            }
            guard first.status == .ready, first.version == 1, first.verdict == "incorrect",
                  first.message.contains("想一想") else { throw HomeworkError.invalid }

            if phase != "resume" {
                step = "discard before revising"
                for change in [false, true] {
                    flow.prepareDraft(revision, newQuestion: change)
                    guard flow.restorablePhoto == nil, flow.draft?.photo == revision else { throw HomeworkError.invalid }
                    flow.discardDraft()
                    guard flow.restorablePhoto == original, flow.confirmDraft() == nil else { throw HomeworkError.invalid }
                }
                if phase == "submit" {
                    print("OK submit")
                    return
                }
            }
            step = "revise"
            flow.prepareDraft(revision, newQuestion: false)
            guard let confirmed = flow.confirmDraft() else { throw HomeworkError.invalid }
            _ = try await run(confirmed)
            let second = try await checked()
            guard second.taskID == first.taskID, second.requestID != first.requestID,
                  second.version == 2, second.verdict == "correct", flow.restorablePhoto == revision else { throw HomeworkError.invalid }

            step = "reject stale deletion"
            do {
                _ = try await run(.clear(first.ref!))
                throw HomeworkError.invalid
            } catch HomeworkError.stale {}

            step = "change question"
            let third = try await run(flow.submit(original, newQuestion: true))
            guard third.taskID != second.taskID, third.poll else { throw HomeworkError.invalid }
            step = "cancel"
            let stopped = try await run(.cancel(third.ref!))
            guard stopped.status == .canceled, stopped.keepsPreview(from: third, action: .cancel(third.ref!)),
                  try await run(.read).keepsPreview(from: stopped, action: .read) else { throw HomeworkError.invalid }
            step = "clear"
            _ = try await run(.clear(stopped.ref!))
            guard !flow.hasPreview, try await run(.read).status == .empty else { throw HomeworkError.invalid }
            print("OK \(phase)")
        } catch {
            print("FAIL \(step)")
            exit(1)
        }
    }
}
