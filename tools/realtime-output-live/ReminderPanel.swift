import AppKit
import AVFoundation

// A foreground-only companion to the existing window. No enrollment, pairing,
// voice session or microphone request is performed here.
@MainActor
final class ReminderPanel: NSObject, AVSpeechSynthesizerDelegate {
    let bar = NSStackView()
    private let menu = NSPopUpButton()
    private let replay = NSButton(title: "重听", target: nil, action: nil)
    private let confirm = NSButton(title: "知道了", target: nil, action: nil)
    private let voice = AVSpeechSynthesizer()
    private var speaking: AVSpeechUtterance?
    private var completion: ((Bool) -> Void)?
    private var timeout, loop: Task<Void, Never>?
    private let session = HomeworkTransport.open()
    private let url: URL
    private let profile: String
    private var current: ReminderEndpoint?
    private var inbox: ReminderInbox?
    private var rendered: [String] = []
    private var visible = false
    private let resize: (Bool) -> Void
    private var pendingOffer: ReminderOffer?
    private var requested, acknowledged: ReminderEndpoint?
    var voiceAvailability: ((Bool) -> Void)?
    weak var client: LiveClient? {
        willSet {
            if newValue !== client {
                pendingOffer = nil
                requested = nil
                acknowledged = nil
                voiceAvailability?(false)
                inbox?.interrupt()
            }
        }
    }

    func offer(_ offer: ReminderOffer) {
        pendingOffer = offer
        enableVoiceIfReady()
    }

    func accepted() {
        acknowledged = requested
        requested = nil
        updateVoiceHint()
    }

    private func updateVoiceHint() {
        guard let current, let inbox, client != nil else { voiceAvailability?(false); return }
        voiceAvailability?(inbox.canAdvertise(acknowledged, endpoint: current,
                                              hasVoice: AVSpeechSynthesisVoice(language:"zh-CN") != nil))
    }

    private func enableVoiceIfReady() {
        guard pendingOffer != nil, let client, let current, let inbox,
              let event = inbox.accept(&pendingOffer, endpoint: current,
                                       hasVoice: AVSpeechSynthesisVoice(language:"zh-CN") != nil) else { return }
        requested = current
        client.acceptReminders(event)
    }

    init(url: URL, profile: String, resize: @escaping (Bool) -> Void) {
        self.url = url
        self.profile = profile
        self.resize = resize
        super.init()
        voice.delegate = self
        bar.translatesAutoresizingMaskIntoConstraints = false
        bar.isHidden = true
        bar.spacing = 6
        menu.setAccessibilityLabel("本机提醒，北京时间")
        menu.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        menu.setContentHuggingPriority(.defaultLow, for: .horizontal)
        menu.target = self
        menu.action = #selector(selectItem)
        confirm.target = self
        confirm.action = #selector(acknowledge)
        replay.target = self
        replay.action = #selector(repeatItem)
        for view in [menu, replay, confirm] { bar.addArrangedSubview(view) }
    }

    private func endpoint() -> ReminderEndpoint? {
        guard let file = try? DeviceIdentity.location(profile: profile, kind: "mac_native"),
              let id = try? DeviceIdentity.load(file, kind: "mac_native") else { return nil }
        return ReminderEndpoint(url: url, device: id.deviceID, credential: id.credential)
    }

    private func active(_ endpoint: ReminderEndpoint) -> Bool {
        visible && NSApp.isActive && bar.window?.occlusionState.contains(.visible) == true &&
        current == endpoint && self.endpoint() == endpoint
    }

    func setForeground(_ value: Bool) {
        guard value != visible else { return }
        visible = value
        loop?.cancel()
        inbox?.suspend()
        hideContents()
        if value {
            loop = Task { [weak self] in
                while !Task.isCancelled {
                    await self?.tick()
                    do { try await Task.sleep(nanoseconds: 3_000_000_000) } catch { return }
                }
            }
        }
    }

    func close() {
        setForeground(false)
        clear()
        session.invalidateAndCancel()
    }

    private func clear() {
        inbox?.reset()
        inbox = nil
        current = nil
        hideContents()
    }

    private func hideContents() {
        voiceAvailability?(false)
        rendered = []
        menu.removeAllItems()
        bar.isHidden = true
        resize(false)
    }

    private func tick() async {
        guard visible else { return }
        guard let endpoint = endpoint() else { clear(); return }
        if current != endpoint {
            clear()
            current = endpoint
            inbox = ReminderInbox(isCurrent: { [weak self] in self?.active(endpoint) == true },
                canSpeak: { [weak self] in
                    guard let self, AVSpeechSynthesisVoice(language: "zh-CN") != nil else { return false }
                    return self.client?.reminderAvailable() ?? true
                }, request: { [session] action in try await endpoint.fetch(action, using: session) },
                speak: { [weak self] text, done in self?.say(text, done) ?? false },
                stop: { [weak self] in self?.stop() })
            inbox?.onChange = { [weak self] in self?.render() }
        }
        await inbox?.poll()
    }

    private var selected: String? { menu.selectedItem?.representedObject as? String }

    private func render() {
        guard visible, NSApp.isActive, bar.window?.occlusionState.contains(.visible) == true else {
            hideContents()
            return
        }
        guard let inbox, let current, active(current) else { clear(); return }
        enableVoiceIfReady()
        updateVoiceHint()
        let rows = inbox.items.reversed()
        let show = !rows.isEmpty || inbox.uncertain
        bar.isHidden = !show
        resize(show)
        let keys = rows.map { $0.id + $0.status.rawValue } + [String(inbox.uncertain)]
        if rendered != keys {
            let previous = selected
            rendered = keys
            menu.removeAllItems()
            let time = DateFormatter()
            time.timeZone = TimeZone(secondsFromGMT: 8 * 3600)
            time.dateFormat = "M月d日 HH:mm"
            if inbox.uncertain { menu.addItem(withTitle: "提醒暂时无法核对，正在重试") }
            for row in rows {
                let title = "\(row.status.label) · \(time.string(from: row.instant!)) · \(row.text)"
                let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
                item.representedObject = row.id
                menu.menu?.addItem(item)
            }
            if let previous, let index = menu.itemArray.firstIndex(where: { ($0.representedObject as? String) == previous }) {
                menu.selectItem(at: index)
            } else if let index = rows.firstIndex(where: { $0.status == .missed || $0.status == .unconfirmed }) {
                menu.selectItem(at: rows.distance(from: rows.startIndex, to: index))
            } else if !rows.isEmpty { menu.selectItem(at: 0) }
        }
        selectItem()
    }

    @objc private func selectItem() {
        let row = inbox?.items.first { $0.id == selected }
        replay.title = row?.status == .missed ? "补听" : "重听"
        replay.isEnabled = row?.canReplay == true && inbox?.speaking == false
        confirm.isEnabled = selected.map { inbox?.canConfirm($0) == true } ?? false
    }

    @objc private func repeatItem() {
        guard let id = selected, let inbox else { return }
        Task { await inbox.replay(id) }
    }

    @objc private func acknowledge() {
        guard let id = selected, let inbox else { return }
        Task { await inbox.confirm(id) }
    }

    func interrupt() { inbox?.interrupt() }

    private func say(_ text: String, _ done: @escaping (Bool) -> Void) -> Bool {
        guard let current, active(current), let chinese = AVSpeechSynthesisVoice(language: "zh-CN"),
              !voice.isSpeaking, client?.reserveReminder() ?? true else { return false }
        let line = AVSpeechUtterance(string: text)
        line.voice = chinese
        speaking = line
        completion = done
        voice.speak(line)
        timeout = Task { [weak self] in
            do { try await Task.sleep(nanoseconds: 90_000_000_000) } catch { return }
            self?.interrupt()
        }
        return true
    }

    private func stop() {
        timeout?.cancel()
        speaking = nil
        completion = nil
        voice.stopSpeaking(at: .immediate)
        client?.releaseReminder()
    }

    private func finish(_ line: AVSpeechUtterance, played: Bool) {
        guard line === speaking else { return }
        timeout?.cancel()
        speaking = nil
        let done = completion
        completion = nil
        client?.releaseReminder()
        done?(played)
        Task { await tick() }
    }

    nonisolated func speechSynthesizer(_ synthesizer: AVSpeechSynthesizer, didFinish utterance: AVSpeechUtterance) {
        Task { @MainActor [weak self] in self?.finish(utterance, played: true) }
    }

    nonisolated func speechSynthesizer(_ synthesizer: AVSpeechSynthesizer, didCancel utterance: AVSpeechUtterance) {
        Task { @MainActor [weak self] in self?.finish(utterance, played: false) }
    }
}

private extension ReminderItem.Status {
    var label: String {
        switch self {
        case .scheduled: return "待提醒"
        case .due: return "已到点"
        case .claimed: return "已领取"
        case .received: return "已收到"
        case .played: return "已播报"
        case .confirmed: return "已确认"
        case .missed: return "错过了"
        case .unconfirmed: return "未确认播完"
        case .canceled: return "已取消"
        }
    }
}
