import Foundation

// Only TestSwiftHomeworkPreview supplies these synthetic session receipts.
@main struct HomeworkPreview {
    static func main() throws {
        func read() throws -> HomeworkResult {
            guard let line = readLine() else { throw HomeworkError.invalid }
            return try HomeworkResult.parse(Data(line.utf8))
        }
        var previous = try read()
        guard previous.verdict == "incorrect" else { throw HomeworkError.invalid }
        var flow = HomeworkFlow()
        let start = flow.begin()
        guard flow.receive(previous, for: start) else { throw HomeworkError.invalid }
        let draft = Data([1, 2, 3])
        flow.prepareDraft(draft, newQuestion: false)
        for version in [2, 3] {
            for status: HomeworkResult.Status in [.pending, .ready] {
                let update = try read()
                guard update.version == version, update.status == status,
                      update.message.contains("你说的答案"),
                      update.keepsPreview(from: previous, action: .read),
                      status == .pending || update.verdict == "correct" else {
                    print("lost original image or oral provenance at version \(version) \(status)")
                    exit(1)
                }
                let token = flow.begin()
                guard flow.receive(update, for: token),
                      case let .submit(photo, task, _, base)? = flow.confirmDraft(),
                      photo == draft, task == previous.taskID, base == update.ref else {
                    print("draft did not follow same-photo revision")
                    exit(1)
                }
                previous = update
            }
        }
        guard let attempted = flow.confirmDraft() else { throw HomeworkError.invalid }
        _ = flow.begin()
        guard flow.failed(.stale, action: attempted) else { throw HomeworkError.invalid }
        let replacement = try read()
        guard replacement.taskID == previous.taskID, replacement.version == 4,
              !replacement.keepsPreview(from: previous, action: .read) else {
            print("kept old image after replacement")
            exit(1)
        }
        let reload = flow.begin()
        guard flow.receive(replacement, for: reload), flow.checkTitle == nil, flow.confirmDraft() == nil else {
            print("draft would overwrite a different photo after conflict")
            exit(1)
        }
    }
}
