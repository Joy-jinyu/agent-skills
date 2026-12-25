import AppKit
import UserNotifications

private struct Item: Decodable, Equatable {
    let id: String
    let who: String
    let place: String
    let time: String
    let text: String
}

private struct Content: Decodable {
    let title: String
    let items: [Item]
    let read: String
    let more: String
    let look: Look
}

private struct Look: Decodable {
    struct Accent: Decodable { let light: String, dark: String, hue: Int }
    let appearance: String
    let accent: Accent
}

// The page states its greys and avatars in OKLCH, so the window does too.
private func oklch(_ l: CGFloat, _ c: CGFloat, _ hue: CGFloat) -> NSColor {
    let a = c * cos(hue * .pi / 180), b = c * sin(hue * .pi / 180)
    let x = pow(l + 0.3963377774 * a + 0.2158037573 * b, 3), y = pow(l - 0.1055613458 * a - 0.0638541728 * b, 3), z = pow(l - 0.0894841775 * a - 1.2914855480 * b, 3)
    func gamma(_ v: CGFloat) -> CGFloat { let u = min(max(v, 0), 1); return u <= 0.0031308 ? 12.92 * u : 1.055 * pow(u, 1 / 2.4) - 0.055 }
    return NSColor(srgbRed: gamma(4.0767416621 * x - 3.3077115913 * y + 0.2309699292 * z), green: gamma(-1.2684380046 * x + 2.6097574011 * y - 0.3413193965 * z),
                   blue: gamma(-0.0041960863 * x - 0.7034186147 * y + 1.7076147010 * z), alpha: 1)
}

private func hex(_ s: String) -> NSColor {
    let v = UInt32(s.dropFirst(), radix: 16) ?? 0
    return NSColor(srgbRed: CGFloat(v >> 16 & 0xff) / 255, green: CGFloat(v >> 8 & 0xff) / 255, blue: CGFloat(v & 0xff) / 255, alpha: 1)
}

// The web console's colours (preview/web/app.css): amber waits for the user, the user's accent acts.
private struct Palette {
    let sheet, foot, ink, soft, line, accent, onAccent, amber, onAmber: NSColor

    init(_ a: Look.Accent) {
        func pick(_ light: NSColor, _ dark: NSColor) -> NSColor {
            NSColor(name: nil) { $0.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? dark : light }
        }
        let h = CGFloat(a.hue)
        sheet = pick(.white, oklch(0.22, 0.014, h))
        foot = pick(oklch(0.972, 0.004, h), oklch(0.20, 0.012, h))
        ink = pick(oklch(0.235, 0.02, h), oklch(0.945, 0.01, h))
        soft = pick(oklch(0.48, 0.02, h), oklch(0.72, 0.02, h))
        line = pick(oklch(0.92, 0.009, h), oklch(0.305, 0.018, h))
        accent = pick(hex(a.light), hex(a.dark))
        onAccent = pick(.white, hex("#0a1412"))
        amber = pick(hex("#f7b718"), hex("#fbbf24"))
        onAmber = hex("#2b1d00")
    }
}

// A view filled with one colour that follows light and dark mode.
private class Fill: NSView {
    var color: NSColor { didSet { needsDisplay = true } }
    init(_ color: NSColor, radius: CGFloat = 0) {
        self.color = color
        super.init(frame: .zero)
        wantsLayer = true
        layer?.cornerRadius = radius
        layer?.cornerCurve = .continuous
        translatesAutoresizingMaskIntoConstraints = false
    }
    required init?(coder: NSCoder) { fatalError("not used") }
    override var wantsUpdateLayer: Bool { true }
    override func updateLayer() { layer?.backgroundColor = color.cgColor }
}

// A flat button: standard ones turn grey in a window that never becomes key, which would hide the main action.
private final class FlatButton: NSButton {
    private let fill: NSColor, ink: NSColor
    init(_ title: String, fill: NSColor, ink: NSColor, target: AnyObject, action: Selector) {
        (self.fill, self.ink) = (fill, ink)
        super.init(frame: .zero)
        self.title = title
        self.target = target
        self.action = action
        isBordered = false
        wantsLayer = true
        font = .systemFont(ofSize: 15, weight: .semibold)
        setButtonType(.momentaryChange)
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: 42).isActive = true
    }
    required init?(coder: NSCoder) { fatalError("not used") }
    override var intrinsicContentSize: NSSize { NSSize(width: super.intrinsicContentSize.width + 44, height: 42) }
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    override var isHighlighted: Bool { didSet { needsDisplay = true } }
    override func draw(_ dirtyRect: NSRect) {
        let shape = NSBezierPath(roundedRect: bounds.insetBy(dx: 0.5, dy: 0.5), xRadius: 12, yRadius: 12)
        (isHighlighted ? fill.blended(withFraction: 0.18, of: .black) ?? fill : fill).setFill()
        shape.fill()
        let text = NSAttributedString(string: title, attributes: [.font: font!, .foregroundColor: ink])
        let size = text.size()
        text.draw(at: NSPoint(x: (bounds.width - size.width) / 2, y: (bounds.height - size.height) / 2))
    }
}

// A person's initial on a colour that stays theirs; the hue is the web console's (avatar in preview/web/app.js).
private final class Avatar: NSView {
    private let letter: String, hue: CGFloat
    init(_ name: String) {
        var hash: UInt32 = 2166136261
        for c in name.unicodeScalars { hash = (hash ^ c.value) &* 16777619 }
        letter = name.first.map { String($0).uppercased() } ?? "?"
        hue = CGFloat((hash >> 8) % 360)
        super.init(frame: .zero)
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: 46).isActive = true
        heightAnchor.constraint(equalToConstant: 46).isActive = true
    }
    required init?(coder: NSCoder) { fatalError("not used") }
    override func draw(_ dirtyRect: NSRect) {
        let dark = effectiveAppearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
        (dark ? oklch(0.36, 0.06, hue) : oklch(0.88, 0.065, hue)).setFill()
        NSBezierPath(roundedRect: bounds, xRadius: 15, yRadius: 15).fill()
        let text = NSAttributedString(string: letter, attributes: [.font: NSFont.systemFont(ofSize: 19, weight: .semibold), .foregroundColor: dark ? oklch(0.88, 0.07, hue) : oklch(0.38, 0.09, hue)])
        let size = text.size()
        text.draw(at: NSPoint(x: (bounds.width - size.width) / 2, y: (bounds.height - size.height) / 2))
    }
}

// The alert window: it floats above other windows on every space, full-screen apps included, until its button is
// pressed. It never takes keyboard focus, so typing elsewhere cannot dismiss it, and it needs no macOS permission.
// The file is read again twice a second: new messages appear in the open window, and it closes when the list is empty.
final class WindowDelegate: NSObject, NSApplicationDelegate {
    private static let shownItems = 4
    private static let width: CGFloat = 600
    private static let inset: CGFloat = 26

    private let file: String
    private var raw = Data()
    private var content: Content?
    private let panel = NSPanel(contentRect: NSRect(x: 0, y: 0, width: WindowDelegate.width, height: 120),
                                styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)

    init(file: String) { self.file = file }

    func applicationDidFinishLaunching(_ note: Notification) {
        panel.level = .modalPanel
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]
        panel.hidesOnDeactivate = false
        panel.isMovableByWindowBackground = true
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        refresh()
        let timer = Timer(timeInterval: 0.5, repeats: true) { [weak self] _ in self?.refresh() }
        RunLoop.main.add(timer, forMode: .common)
    }

    private func refresh() {
        // A missing file means the server that asked for this window is gone.
        guard let data = FileManager.default.contents(atPath: file) else { exit(0) }
        if data == raw { return }
        guard let next = try? JSONDecoder().decode(Content.self, from: data) else {
            if content == nil { exit(1) }
            return
        }
        if next.items.isEmpty { exit(0) }
        let known = Set(content?.items.map(\.id) ?? [])
        let isNew = next.items.contains { !known.contains($0.id) }
        let first = content == nil
        raw = data
        content = next
        render(next, first: first, isNew: isNew)
        if isNew { NSSound(named: "Glass")?.play() }
    }

    private func label(_ text: String, _ font: NSFont, _ color: NSColor, lines: Int = 1, width: CGFloat? = nil) -> NSTextField {
        let field = lines == 1 ? NSTextField(labelWithString: text) : NSTextField(wrappingLabelWithString: text)
        field.font = font
        field.textColor = color
        field.maximumNumberOfLines = lines
        field.isSelectable = false
        if lines == 1 {
            field.lineBreakMode = .byTruncatingTail
        } else {
            field.cell?.truncatesLastVisibleLine = true
        }
        if let width { field.preferredMaxLayoutWidth = width }
        field.translatesAutoresizingMaskIntoConstraints = false
        return field
    }

    private func row(_ item: Item, _ colors: Palette) -> NSView {
        let textWidth = WindowDelegate.width - 2 * WindowDelegate.inset - 46 - 16
        let who = label(item.who, .systemFont(ofSize: 16, weight: .semibold), colors.ink)
        let place = label(item.place, .systemFont(ofSize: 14), colors.soft)
        let time = label(item.time, .monospacedDigitSystemFont(ofSize: 13, weight: .regular), colors.soft)
        let text = label(item.text, .systemFont(ofSize: 17), colors.ink, lines: 8, width: textWidth)
        let avatar = Avatar(item.who)
        let row = NSView()
        row.translatesAutoresizingMaskIntoConstraints = false
        for v in [avatar, who, place, time, text] { row.addSubview(v) }
        // A long place gives way before the name, and the time never does.
        who.setContentCompressionResistancePriority(.defaultHigh, for: .horizontal)
        place.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        time.setContentCompressionResistancePriority(.required, for: .horizontal)
        NSLayoutConstraint.activate([
            avatar.leadingAnchor.constraint(equalTo: row.leadingAnchor), avatar.topAnchor.constraint(equalTo: row.topAnchor, constant: 1),
            who.leadingAnchor.constraint(equalTo: avatar.trailingAnchor, constant: 16), who.topAnchor.constraint(equalTo: row.topAnchor),
            place.leadingAnchor.constraint(equalTo: who.trailingAnchor, constant: 9), place.lastBaselineAnchor.constraint(equalTo: who.lastBaselineAnchor),
            time.leadingAnchor.constraint(greaterThanOrEqualTo: place.trailingAnchor, constant: 10), time.trailingAnchor.constraint(equalTo: row.trailingAnchor),
            time.lastBaselineAnchor.constraint(equalTo: who.lastBaselineAnchor),
            text.leadingAnchor.constraint(equalTo: who.leadingAnchor), text.trailingAnchor.constraint(lessThanOrEqualTo: row.trailingAnchor),
            text.topAnchor.constraint(equalTo: who.bottomAnchor, constant: 5),
            row.bottomAnchor.constraint(greaterThanOrEqualTo: text.bottomAnchor), row.bottomAnchor.constraint(greaterThanOrEqualTo: avatar.bottomAnchor),
        ])
        return row
    }

    private func render(_ c: Content, first: Bool, isNew: Bool) {
        let colors = Palette(c.look.accent)
        // nil follows macOS.
        panel.appearance = ["light": NSAppearance.Name.aqua, "dark": .darkAqua][c.look.appearance].flatMap { NSAppearance(named: $0) }
        let inset = WindowDelegate.inset
        let icon = NSImageView(image: NSApp.applicationIconImage)
        icon.translatesAutoresizingMaskIntoConstraints = false
        let title = label(c.title, .systemFont(ofSize: 21, weight: .bold), colors.onAmber)

        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 22
        stack.translatesAutoresizingMaskIntoConstraints = false
        for item in c.items.prefix(WindowDelegate.shownItems) {
            let r = row(item, colors)
            stack.addArrangedSubview(r)
            r.widthAnchor.constraint(equalTo: stack.widthAnchor).isActive = true
        }

        let root = Fill(colors.sheet, radius: 24)
        root.layer?.masksToBounds = true
        let bar = Fill(colors.amber), foot = Fill(colors.foot), rule = Fill(colors.line)
        let read = FlatButton(c.read, fill: colors.accent, ink: colors.onAccent, target: self, action: #selector(acknowledge))
        let hidden = c.items.count - WindowDelegate.shownItems
        let more = label(hidden > 0 ? c.more.replacingOccurrences(of: "%d", with: String(hidden)) : "", .systemFont(ofSize: 14), colors.soft)
        for v in [bar, icon, title, stack, foot] { root.addSubview(v) }
        for v in [rule, more, read] { foot.addSubview(v) }
        NSLayoutConstraint.activate([
            root.widthAnchor.constraint(equalToConstant: WindowDelegate.width),
            bar.topAnchor.constraint(equalTo: root.topAnchor), bar.leadingAnchor.constraint(equalTo: root.leadingAnchor),
            bar.trailingAnchor.constraint(equalTo: root.trailingAnchor), bar.heightAnchor.constraint(equalToConstant: 72),
            icon.centerYAnchor.constraint(equalTo: bar.centerYAnchor), icon.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: inset - 2),
            icon.widthAnchor.constraint(equalToConstant: 50), icon.heightAnchor.constraint(equalToConstant: 50),
            title.leadingAnchor.constraint(equalTo: icon.trailingAnchor, constant: 13), title.centerYAnchor.constraint(equalTo: icon.centerYAnchor),
            title.trailingAnchor.constraint(lessThanOrEqualTo: root.trailingAnchor, constant: -inset),
            stack.topAnchor.constraint(equalTo: bar.bottomAnchor, constant: 24),
            stack.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: inset), stack.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -inset),
            foot.topAnchor.constraint(equalTo: stack.bottomAnchor, constant: 26), foot.leadingAnchor.constraint(equalTo: root.leadingAnchor),
            foot.trailingAnchor.constraint(equalTo: root.trailingAnchor), foot.bottomAnchor.constraint(equalTo: root.bottomAnchor),
            rule.topAnchor.constraint(equalTo: foot.topAnchor), rule.leadingAnchor.constraint(equalTo: foot.leadingAnchor),
            rule.trailingAnchor.constraint(equalTo: foot.trailingAnchor), rule.heightAnchor.constraint(equalToConstant: 1),
            more.leadingAnchor.constraint(equalTo: foot.leadingAnchor, constant: inset), more.centerYAnchor.constraint(equalTo: read.centerYAnchor),
            read.trailingAnchor.constraint(equalTo: foot.trailingAnchor, constant: -18), read.topAnchor.constraint(equalTo: foot.topAnchor, constant: 17),
            read.bottomAnchor.constraint(equalTo: foot.bottomAnchor, constant: -16), read.widthAnchor.constraint(greaterThanOrEqualToConstant: 132),
        ])
        // Later updates grow or shrink downwards, from wherever the user has moved the window.
        let top = panel.frame.maxY
        panel.contentView = root
        root.layoutSubtreeIfNeeded()
        panel.setContentSize(root.fittingSize)
        if first, let screen = NSScreen.main?.visibleFrame {
            panel.setFrameOrigin(NSPoint(x: screen.midX - panel.frame.width / 2, y: max(screen.minY, screen.maxY - panel.frame.height - screen.height / 6)))
        } else {
            panel.setFrameOrigin(NSPoint(x: panel.frame.minX, y: top - panel.frame.height))
        }
        if isNew && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion { popIn() }
        panel.orderFrontRegardless()
        panel.invalidateShadow()
    }

    // The window drops into place with a small bounce, so a new message catches the eye.
    private func popIn() {
        let end = panel.frame
        let bounce = CAKeyframeAnimation()
        let path = CGMutablePath()
        path.move(to: CGPoint(x: end.minX, y: end.minY + 46))
        for dy in [CGFloat(-12), 6, 0] { path.addLine(to: CGPoint(x: end.minX, y: end.minY + dy)) }
        bounce.path = path
        bounce.keyTimes = [0, 0.45, 0.75, 1]
        bounce.timingFunctions = Array(repeating: CAMediaTimingFunction(name: .easeInEaseOut), count: 3)
        bounce.duration = 0.5
        panel.animations = ["frameOrigin": bounce]
        panel.animator().setFrameOrigin(end.origin)
    }

    @objc private func acknowledge() {
        // Only what was on screen; the rest comes up in the next window.
        print((content?.items ?? []).prefix(WindowDelegate.shownItems).map(\.id).joined(separator: " "))
        exit(0)
    }
}

// Prints the app's notification permission as JSON, asking the user for it first when request is true.
final class PermissionDelegate: NSObject, NSApplicationDelegate {
    private let request: Bool

    init(request: Bool) { self.request = request }

    func applicationDidFinishLaunching(_ note: Notification) {
        // Nobody answered the prompt: report what is known instead of hanging.
        DispatchQueue.main.asyncAfter(deadline: .now() + (request ? 60 : 5)) { exit(1) }
        guard request else { return report() }
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in self.report() }
    }

    private func report() {
        UNUserNotificationCenter.current().getNotificationSettings { s in
            let authorization: String
            switch s.authorizationStatus {
            case .authorized: authorization = "authorized"
            case .provisional: authorization = "provisional"
            case .denied: authorization = "denied"
            default: authorization = "notDetermined"
            }
            let style = s.alertStyle == .alert ? "alert" : s.alertStyle == .banner ? "banner" : "none"
            print("{\"supported\":true,\"authorization\":\"\(authorization)\",\"style\":\"\(style)\"}")
            exit(0)
        }
    }
}
