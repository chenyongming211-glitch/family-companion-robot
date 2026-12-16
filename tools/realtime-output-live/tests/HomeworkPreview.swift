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
                previous = update
            }
        }
        let replacement = try read()
        guard replacement.taskID == previous.taskID, replacement.version == 4,
              !replacement.keepsPreview(from: previous, action: .read) else {
            print("kept old image after replacement")
            exit(1)
        }
    }
}
