import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

// The Go integration test supplies an isolated loopback URL and temporary credentials.
@main
struct ReminderBridge {
    @MainActor
    static func main() async {
        guard let address = readLine(), let url = URL(string: address),
              let device = readLine(), let key = readLine(),
              let endpoint = ReminderEndpoint(url: url, device: device, credential: key) else { exit(1) }
        let network = HomeworkTransport.open()
        defer { network.invalidateAndCancel() }
        var playback: ((Bool) -> Void)?
        var count = 0
        let box = ReminderInbox(isCurrent: { true }, canSpeak: { true },
            request: { try await endpoint.fetch($0, using: network) },
            speak: { text, done in
                guard text.contains("桥接测试") else { exit(2) }
                count += 1
                playback = done
                return true
            }, stop: { exit(3) })
        await box.poll()
        await box.poll()
        guard count == 1, let row = box.items.first, row.status == .received,
              !box.canConfirm(row.id), let playback else { exit(4) }
        playback(true)
        await box.poll()
        guard box.canConfirm(row.id) else { exit(5) }
        await box.confirm(row.id)
        await box.poll()
        guard box.items.first?.status == .confirmed, count == 1 else { exit(6) }
    }
}
