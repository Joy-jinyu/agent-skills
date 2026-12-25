import AppKit
import SwiftUI
import UserNotifications

// A window that never becomes active still has to react to the first click.
private final class ClickView: NSHostingView<AlertView> {
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
}

// The alert window: it floats above other windows on every space, full-screen apps included, until its messages are
// handled. It never takes keyboard focus, so typing elsewhere cannot dismiss it, and it needs no macOS permission.
// Each handled message's id is printed at once. The file is read again twice a second: new messages appear in the open
// window, and it closes when the list is empty. What it looks like is in designs.swift.
final class WindowDelegate: NSObject, NSApplicationDelegate {
    private let file: String
    private var raw = Data()
    private var content: AlertContent?
    // Handled here, but maybe still in the file until the server has read their ids.
    private var handled = Set<String>()
    private let panel = NSPanel(contentRect: NSRect(x: 0, y: 0, width: 600, height: 200),
                                styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)

    init(file: String) { self.file = file }

    func applicationDidFinishLaunching(_ note: Notification) {
        panel.level = .modalPanel
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]
        panel.hidesOnDeactivate = false
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        refresh()
        let timer = Timer(timeInterval: 0.5, repeats: true) { [weak self] _ in self?.refresh() }
        RunLoop.main.add(timer, forMode: .common)
    }

    private func refresh() {
        // The server that asked for this window is gone when the file is missing, or when it was killed and this process
        // has a new parent.
        if getppid() == 1 { exit(0) }
        guard let data = FileManager.default.contents(atPath: file) else { exit(0) }
        if data == raw { return }
        guard let next = try? JSONDecoder().decode(AlertContent.self, from: data) else {
            if content == nil { exit(3) }
            return
        }
        raw = data
        show(next)
    }

    private func show(_ next: AlertContent) {
        // Gone from the file: the server has dealt with it, and may use the id again (the next outage, the next test).
        handled.formIntersection(next.items.map(\.id))
        let left = next.items.filter { !handled.contains($0.id) }
        if left.isEmpty { exit(0) }
        let known = Set(content?.items.map(\.id) ?? [])
        let isNew = left.contains { !known.contains($0.id) }
        let moved = content?.design != next.design
        content = next
        let shown = AlertContent(design: next.design, title: next.title, items: left, read: next.read, readAll: next.readAll, open: next.open, more: next.more, look: next.look)
        // nil follows macOS.
        panel.appearance = ["light": NSAppearance.Name.aqua, "dark": .darkAqua][next.look.appearance].flatMap { NSAppearance(named: $0) }
        let view = ClickView(rootView: AlertView(content: shown, open: { [weak self] in self?.open($0) }, dismiss: { [weak self] in self?.finish($0) }))
        // Later updates grow or shrink from the top edge, wherever the user has moved the window.
        let old = panel.frame
        panel.contentView = view
        panel.setContentSize(view.fittingSize)
        let size = panel.frame.size
        if moved, let screen = NSScreen.main?.visibleFrame {
            panel.setFrameOrigin(origin(for: next.design, size, on: screen))
        } else {
            let x = next.design == "cards" ? old.maxX - size.width : old.midX - size.width / 2
            panel.setFrameOrigin(NSPoint(x: x, y: old.maxY - size.height))
        }
        if isNew && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion { popIn() }
        panel.orderFrontRegardless()
        panel.invalidateShadow()
        if isNew { NSSound(named: "Glass")?.play() }
    }

    private func origin(for design: String, _ size: NSSize, on screen: NSRect) -> NSPoint {
        switch design {
        case "bar": return NSPoint(x: screen.midX - size.width / 2, y: screen.maxY - size.height - 14)
        case "cards": return NSPoint(x: screen.maxX - size.width - 20, y: screen.maxY - size.height - 16)
        default: return NSPoint(x: screen.midX - size.width / 2, y: max(screen.minY, screen.maxY - size.height - screen.height / 6))
        }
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

    private func open(_ item: AlertItem) {
        guard let app = URL(string: item.link) else { return finish([item]) }
        if NSWorkspace.shared.urlForApplication(toOpen: app) != nil {
            NSWorkspace.shared.open(app)
        } else if let web = URL(string: item.web), web.scheme == "https" {
            NSWorkspace.shared.open(web)
        }
        finish([item])
    }

    private func finish(_ items: [AlertItem]) {
        print(items.map(\.id).joined(separator: " "))
        fflush(stdout)
        handled.formUnion(items.map(\.id))
        if let content = content { show(content) }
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
