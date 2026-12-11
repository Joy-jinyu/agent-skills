import AppKit
import UserNotifications

// Posts one macOS notification under this app's own name and icon:
//   notifier --title T [--subtitle S] [--body B] [--group G] [--on-click CMD]
// A click relaunches the app, which runs CMD with /bin/sh and quits. When notifications are not allowed for the app,
// the same text goes out through osascript instead, so an alert is never lost (it then shows Script Editor's icon).
final class Delegate: NSObject, NSApplicationDelegate, UNUserNotificationCenterDelegate {
    private var args: [String: String] = [:]

    func applicationDidFinishLaunching(_ note: Notification) {
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        var it = CommandLine.arguments.dropFirst().makeIterator()
        while let k = it.next() {
            if k.hasPrefix("--"), let v = it.next() { args[String(k.dropFirst(2))] = v }
        }
        guard let title = args["title"] else {
            // Launched by a click: didReceive runs the command; quit if no response arrives.
            DispatchQueue.main.asyncAfter(deadline: .now() + 5) { NSApp.terminate(nil) }
            return
        }
        // The first run shows a permission prompt; if nobody answers it, send through osascript instead of waiting
        // forever, so instances never pile up.
        DispatchQueue.main.asyncAfter(deadline: .now() + 30) { self.osascriptFallback(title: title) }
        center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
            guard granted else {
                DispatchQueue.main.async { self.osascriptFallback(title: title) }
                return
            }
            let c = UNMutableNotificationContent()
            c.title = title
            c.subtitle = self.args["subtitle"] ?? ""
            c.body = self.args["body"] ?? ""
            c.sound = .default
            if let g = self.args["group"] { c.threadIdentifier = g }
            if let cmd = self.args["on-click"] { c.userInfo = ["cmd": cmd] }
            let req = UNNotificationRequest(identifier: self.args["group"] ?? UUID().uuidString, content: c, trigger: nil)
            center.add(req) { err in
                DispatchQueue.main.async {
                    if err != nil { self.osascriptFallback(title: title) } else { self.done = true; self.quit(0) }
                }
            }
        }
    }

    private var done = false

    private func osascriptFallback(title: String) {
        if done { return }
        done = true
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        // Text goes in as arguments, never into the script, so quotes in names cannot inject AppleScript.
        p.arguments = ["-e", "on run argv", "-e",
                       "display notification (item 3 of argv) with title (item 1 of argv) subtitle (item 2 of argv)",
                       "-e", "end run", title, args["subtitle"] ?? "", args["body"] ?? ""]
        try? p.run()
        p.waitUntilExit()
        quit(p.terminationStatus == 0 ? 0 : 1)
    }

    private func quit(_ code: Int32) {
        DispatchQueue.main.async { exit(code) }
    }

    func userNotificationCenter(_ c: UNUserNotificationCenter, willPresent n: UNNotification,
                                withCompletionHandler done: @escaping (UNNotificationPresentationOptions) -> Void) {
        done([.banner, .sound])
    }

    func userNotificationCenter(_ c: UNUserNotificationCenter, didReceive r: UNNotificationResponse,
                                withCompletionHandler done: @escaping () -> Void) {
        if let cmd = r.notification.request.content.userInfo["cmd"] as? String {
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/bin/sh")
            p.arguments = ["-c", cmd]
            try? p.run()
            p.waitUntilExit()
        }
        done()
        NSApp.terminate(nil)
    }
}

let app = NSApplication.shared
let delegate = Delegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)
app.run()
