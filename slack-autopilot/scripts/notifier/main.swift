import AppKit

// The app's modes: --window shows the alert window, --permission reports or requests the notification permission, and
// everything else (including a launch by a clicked notification) is one banner.
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let delegate: NSApplicationDelegate
let argv = CommandLine.arguments
if argv.count == 3, argv[1] == "--window" {
    delegate = WindowDelegate(file: argv[2])
} else if argv.count == 3, argv[1] == "--permission" {
    delegate = PermissionDelegate(request: argv[2] == "request")
} else {
    delegate = BannerDelegate()
}
app.delegate = delegate
app.run()
