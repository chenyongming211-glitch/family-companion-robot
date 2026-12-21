import AppKit
import ImageIO
import UniformTypeIdentifiers

// Decode on a background queue. Create a new upright image and copy no
// EXIF, location, filename or other metadata into the upload.
private func prepareHomeworkJPEG(_ url: URL) throws -> Data {
    guard url.isFileURL, (try url.resourceValues(forKeys: [.isRegularFileKey])).isRegularFile == true else {
        throw HomeworkError.invalid
    }
    let file = try FileHandle(forReadingFrom: url)
    defer { try? file.close() }
    guard let data = try file.read(upToCount: (8 << 20) + 1), data.count <= 8 << 20 else {
        throw HomeworkError.tooLarge
    }
    guard let source = CGImageSourceCreateWithData(data as CFData, nil),
          let type = CGImageSourceGetType(source) as String?,
          [UTType.jpeg.identifier, UTType.png.identifier].contains(type),
          CGImageSourceGetCount(source) == 1,
          let info = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
          let w = info[kCGImagePropertyPixelWidth] as? Int, let h = info[kCGImagePropertyPixelHeight] as? Int
    else { throw HomeworkError.invalid }
    guard (1...8192).contains(w), (1...8192).contains(h), w*h <= 16_000_000 else { throw HomeworkError.tooLarge }
    let options: [CFString: Any] = [kCGImageSourceCreateThumbnailWithTransform: true,
        kCGImageSourceCreateThumbnailFromImageAlways: true, kCGImageSourceThumbnailMaxPixelSize: 2560]
    guard let input = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary),
          let canvas = CGContext(data: nil, width: input.width, height: input.height, bitsPerComponent: 8,
                                 bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(),
                                 bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue) else { throw HomeworkError.invalid }
    let rect = CGRect(x: 0, y: 0, width: input.width, height: input.height)
    canvas.setFillColor(gray: 1, alpha: 1)
    canvas.fill(rect)
    canvas.draw(input, in: rect)
    let buffer = NSMutableData()
    guard let image = canvas.makeImage(),
          let destination = CGImageDestinationCreateWithData(buffer, UTType.jpeg.identifier as CFString, 1, nil)
    else { throw HomeworkError.invalid }
    CGImageDestinationAddImage(destination, image, [kCGImageDestinationLossyCompressionQuality: 0.92] as CFDictionary)
    guard CGImageDestinationFinalize(destination) else { throw HomeworkError.invalid }
    guard buffer.length <= 8 << 20 else { throw HomeworkError.tooLarge }
    return buffer as Data
}

@MainActor
final class HomeworkPanel: NSView {
    private let endpoint: HomeworkEndpoint
    private let session = HomeworkTransport.open()
    private var flow = HomeworkFlow()
    private var poll: DispatchWorkItem?
    private var request: URLSessionDataTask?
    private var picker: NSOpenPanel?
    private var confirmation: NSAlert?
    private let preview = NSImageView()
    private lazy var placeholder = NSTextField(wrappingLabelWithString: "选一张题图，我们一起看看。")
    private let text = NSTextView()
    private let title = NSTextField(labelWithString: "一起看题")
    private lazy var choose = button("选题图", #selector(selectImage))
    private lazy var change = button("换题", #selector(selectImage))
    private lazy var check = button("检查", #selector(submit))
    private lazy var discard = button("取消选图", #selector(discardImage))
    private lazy var refresh = button("刷新", #selector(readResult))
    private lazy var stop = button("取消检查", #selector(cancelCheck))
    private lazy var clear = button("清除", #selector(clearTask))

    private func button(_ name: String, _ action: Selector) -> NSButton {
        NSButton(title: name, target: self, action: action)
    }

    required init?(coder: NSCoder) { nil }
    init(endpoint: HomeworkEndpoint) {
        self.endpoint = endpoint
        super.init(frame: .zero)
        translatesAutoresizingMaskIntoConstraints = false
        title.font = .systemFont(ofSize: 17, weight: .semibold)
        preview.imageScaling = .scaleProportionallyUpOrDown
        preview.setContentCompressionResistancePriority(.defaultLow, for: .vertical)
        preview.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        preview.setAccessibilityLabel("待检查的题图")
        let scroll = NSScrollView()
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        text.isEditable = false
        text.isSelectable = true
        text.drawsBackground = false
        text.autoresizingMask = [.width]
        text.textContainer?.widthTracksTextView = true
        text.font = .systemFont(ofSize: 15)
        text.textColor = .labelColor
        scroll.documentView = text
        placeholder.font = .systemFont(ofSize: 17, weight: .medium)
        placeholder.alignment = .center
        placeholder.textColor = .secondaryLabelColor
        let actions = NSStackView(views: [choose, change, check, discard, refresh, stop, clear])
        actions.spacing = 4
        let rule = NSBox()
        rule.boxType = .separator
        for v in [rule, title, preview, placeholder, scroll, actions] as [NSView] {
            v.translatesAutoresizingMaskIntoConstraints = false
            addSubview(v)
        }
        NSLayoutConstraint.activate([
            rule.topAnchor.constraint(equalTo: topAnchor), rule.leadingAnchor.constraint(equalTo: leadingAnchor),
            rule.trailingAnchor.constraint(equalTo: trailingAnchor),
            title.topAnchor.constraint(equalTo: rule.bottomAnchor, constant: 12),
            title.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 4),
            preview.topAnchor.constraint(equalTo: title.bottomAnchor, constant: 6),
            preview.leadingAnchor.constraint(equalTo: leadingAnchor), preview.trailingAnchor.constraint(equalTo: trailingAnchor),
            preview.bottomAnchor.constraint(equalTo: scroll.topAnchor, constant: -8),
            placeholder.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 12),
            placeholder.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -12),
            placeholder.centerYAnchor.constraint(equalTo: preview.centerYAnchor),
            scroll.leadingAnchor.constraint(equalTo: leadingAnchor), scroll.trailingAnchor.constraint(equalTo: trailingAnchor),
            scroll.heightAnchor.constraint(equalToConstant: 76),
            scroll.bottomAnchor.constraint(equalTo: actions.topAnchor, constant: -10),
            actions.centerXAnchor.constraint(equalTo: centerXAnchor), actions.bottomAnchor.constraint(equalTo: bottomAnchor)
        ])
        readResult()
    }

    func disconnect() {
        flow.reset()
        poll?.cancel()
        request?.cancel()
        session.invalidateAndCancel()
        picker?.cancel(nil)
        if let sheet = confirmation?.window { window?.endSheet(sheet, returnCode: .cancel) }
        preview.image = nil
        text.string = ""
        removeFromSuperview()
    }

    private func render(_ notice: String? = nil) {
        let draft = flow.draft != nil
        let hasTask = flow.current?.ref != nil
        title.stringValue = draft ? "检查前确认题图" : "一起看题"
        placeholder.isHidden = preview.image != nil || flow.current == nil
        placeholder.stringValue = hasTask ? "本次没有保留题图预览" : "每次一道题，拍清题目和你的答案"
        text.string = notice ?? flow.message ?? "正在读取上一次的检查进度…"
        text.scrollToBeginningOfDocument(nil)
        choose.title = draft ? "重选" : (hasTask ? "改后再查" : "选题图")
        choose.isHidden = flow.current == nil || (draft && flow.checkTitle == nil)
        change.isHidden = draft || !hasTask
        check.title = flow.checkTitle ?? "检查"
        check.isHidden = flow.checkTitle == nil
        discard.isHidden = !draft
        refresh.isHidden = draft && flow.current != nil
        stop.isHidden = draft || flow.current?.status != .pending
        clear.isHidden = draft || !hasTask
        for b in [choose, change, check, discard, refresh, stop, clear] { b.isEnabled = !flow.busy }
    }

    @objc private func selectImage(_ sender: NSButton) {
        guard let window, !flow.busy, flow.current != nil else { return }
        poll?.cancel()
        let token = flow.begin()
        let newQuestion = sender === change
        let panel = NSOpenPanel()
        picker = panel
        panel.allowedContentTypes = [.jpeg, .png]
        panel.allowsMultipleSelection = false
        panel.message = "请选择单张 JPEG 或 PNG，最多 8 MB。确认检查后才会上传。"
        panel.beginSheetModal(for: window) { [weak self] answer in
            guard let self, token == self.flow.generation else { return }
            self.picker = nil
            let replacing = self.flow.draft != nil
            guard let changing = self.flow.finishPicker(accepted: answer == .OK, newQuestion: newQuestion) else {
                self.scheduleRead()
                return
            }
            if replacing { self.preview.image = nil }
            guard let url = panel.url else {
                self.flow.finish()
                self.render("没有读取到图片，请重新选图。")
                self.scheduleRead()
                return
            }
            self.render("正在准备题图…")
            DispatchQueue.global(qos: .userInitiated).async {
                let prepared = Result { try prepareHomeworkJPEG(url) }
                DispatchQueue.main.async { [weak self] in
                    guard let self, self.flow.generation == token else { return }
                    self.flow.finish()
                    do {
                        let data = try prepared.get()
                        guard let image = NSImage(data: data) else { throw HomeworkError.invalid }
                        self.flow.prepareDraft(data, newQuestion: changing)
                        self.preview.image = image
                        self.render("确认题目和作答清晰后再点检查。题图会发到云端分析，7 天后到期并定期清理。对话中可主动清除。")
                    } catch {
                        self.render((error as? HomeworkError) == .tooLarge ? HomeworkError.tooLarge.message : "无法打开图片，请重选一张清晰的 JPEG 或 PNG。")
                        self.scheduleRead()
                    }
                }
            }
        }
    }

    @objc private func discardImage() {
        flow.discardDraft()
        preview.image = nil
        showCurrentResult()
    }

    @objc private func submit() {
        guard let action = flow.confirmDraft() else { return }
        send(action)
    }

    @objc private func cancelCheck() {
        if let ref = flow.current?.ref { send(.cancel(ref)) }
    }

    @objc private func clearTask() {
        guard let ref = flow.current?.ref, let window, !flow.busy else { return }
        poll?.cancel()
        let token = flow.begin()
        let alert = NSAlert()
        confirmation = alert
        alert.messageText = "清除这道题？"
        alert.informativeText = "将删除这道题的云端题图、口述补充、检查结果和关联追问。清除后无法恢复。"
        alert.addButton(withTitle: "保留")
        alert.addButton(withTitle: "清除")
        alert.beginSheetModal(for: window) { [weak self] answer in
            guard let self, self.flow.generation == token else { return }
            self.confirmation = nil
            if let action = self.flow.finishClear(ref, confirmed: answer == .alertSecondButtonReturn) {
                if case .read = action { self.send(action, notice: "题目有更新，未清除。正在同步…") }
                else { self.send(action) }
            } else {
                self.scheduleRead()
            }
        }
    }

    @objc private func readResult() { send(.read) }

    func homeworkChanged() { scheduleRead(changed: true) }

    private func showCurrentResult() {
        // An immediate GET renders its own progress with the controls still disabled.
        scheduleRead()
        if !flow.busy { render() }
    }

    private func scheduleRead(changed: Bool = false) {
        switch flow.nextRead(changed: changed) {
        case .none: return
        case .now: send(.read, notice: "正在同步检查进度…"); return
        case .poll: break
        }
        let token = flow.generation
        let work = DispatchWorkItem { [weak self] in
            guard let self, self.flow.generation == token else { return }
            self.send(.read)
        }
        poll?.cancel()
        poll = work
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5, execute: work)
    }

    private func send(_ action: HomeworkAction, notice: String? = nil) {
        guard !flow.busy else { return }
        poll?.cancel()
        let token = flow.begin()
        render(notice ?? actionMessage(action))
        do {
            let req = try endpoint.request(action)
            request = session.dataTask(with: req) { [weak self] data, reply, error in
                let outcome = Result { try HomeworkTransport.result(data: data, response: reply, error: error) }
                DispatchQueue.main.async {
                    guard let self, self.flow.generation == token else { return }
                    self.request = nil
                    do {
                        let result = try outcome.get()
                        let previous = self.flow.current
                        guard self.flow.receive(result, for: token, action: action) else { throw HomeworkError.uncertain }
                        if self.flow.draft == nil && !result.keepsPreview(from: previous, action: action) {
                            self.preview.image = nil
                        }
                        self.showCurrentResult()
                    } catch { self.failure(error, action: action) }
                }
            }
            request?.resume()
        } catch { failure(error, action: action) }
    }

    private func actionMessage(_ action: HomeworkAction) -> String {
        switch action {
        case .submit: return "正在提交题图…"
        case .cancel: return "正在取消检查…"
        case .clear: return "正在清除题目…"
        case .read where flow.draft != nil: return "正在核对题目，新照片还没提交…"
        case .read: return flow.message ?? "正在读取检查进度…"
        }
    }

    private func failure(_ error: Error, action: HomeworkAction) {
        let reason = error as? HomeworkError ?? .uncertain
        if flow.failed(reason, action: action) { send(.read); return }
        if flow.draft != nil { render(); return }
        preview.image = nil
        render(reason.message)
        scheduleRead()
    }
}
