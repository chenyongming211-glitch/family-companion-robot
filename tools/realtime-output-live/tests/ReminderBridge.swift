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
        let delivery = CommandLine.arguments.contains("--delivery")
        let mode = delivery ? readLine() : "online"
        guard mode == "online" || mode == "missed" else { exit(9) }
        var count = 0
        let box = ReminderInbox(isCurrent: { true }, canSpeak: { true },
            request: { try await endpoint.fetch($0, using: network) },
            speak: { text, done in
                guard text == "小满提醒你，" + (delivery ? "喝水" : "桥接测试") else { exit(2) }
                count += 1
                playback = done
                return true
            }, stop: { exit(3) })
        await box.poll()
        if CommandLine.arguments.contains("--offer") {
            guard let line = readLine(), let data = line.data(using: .utf8),
                  let ready = try? JSONSerialization.jsonObject(with: data) as? [String:Any] else { exit(7) }
            var pending = ReminderOffer(event: ready, endpoint: endpoint, kind: "mac_native", speakerTest: false)
            guard let event = box.accept(&pending, endpoint: endpoint, hasVoice: true),
                  let reply = try? JSONSerialization.data(withJSONObject: event) else { exit(8) }
            FileHandle.standardOutput.write(reply)
            return
        }
        await box.poll()
        if mode == "missed" {
            guard count == 0, let row = box.items.first, row.status == .missed,
                  row.canReplay, !box.canConfirm(row.id) else { exit(10) }
            await box.replay(row.id)
            guard count == 1, let playback else { exit(11) }
            playback(true)
            await box.poll()
            guard count == 1, box.items.first?.status == .missed,
                  !box.canConfirm(row.id) else { exit(12) }
            return
        }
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
