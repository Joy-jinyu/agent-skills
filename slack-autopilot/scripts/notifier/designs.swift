import AppKit
import SwiftUI

// The alert window's content, as scripts/preview/alerter.go writes it.
struct AlertItem: Decodable, Equatable, Identifiable {
    let id: String
    let who: String
    let place: String
    let time: String
    let text: String
    let link: String // opens the message in the Slack app; empty when there is nothing to open
    let web: String // the same message in a browser, for when Slack is not installed
}

struct AlertLook: Decodable {
    struct Accent: Decodable { let light: String, dark: String }
    let appearance: String
    let accent: Accent
}

struct AlertContent: Decodable {
    let design: String
    let title: String
    let items: [AlertItem]
    let read: String
    let readAll: String
    let open: String
    let more: String
    let look: AlertLook
}

func color(_ hex: String) -> Color {
    let v = UInt32(hex.dropFirst(), radix: 16) ?? 0
    return Color(.sRGB, red: Double(v >> 16 & 0xff) / 255, green: Double(v >> 8 & 0xff) / 255, blue: Double(v & 0xff) / 255)
}

private struct Ink {
    let sheet, sub, fg, dim, line, accent, onAccent: Color
    init(_ scheme: ColorScheme, _ a: AlertLook.Accent) {
        let dark = scheme == .dark
        sheet = dark ? color("#212124") : .white
        sub = dark ? color("#343438") : color("#f3f2f4")
        fg = dark ? color("#f1f0f1") : color("#1d1c1d")
        dim = dark ? color("#a9a7aa") : color("#696769")
        line = dark ? Color.white.opacity(0.13) : Color.black.opacity(0.12)
        accent = color(dark ? a.dark : a.light)
        onAccent = dark ? color("#0a1412") : .white
    }
}

private let aubergine = color("#4a154b"), lilac = color("#d9c3db")

// Slack's own icon, read from the installed app so that none is shipped here; this app's icon without it.
private let slackIcon: NSImage = {
    let ws = NSWorkspace.shared
    guard let url = ws.urlForApplication(withBundleIdentifier: "com.tinyspeck.slackmacgap") else { return NSApp.applicationIconImage }
    return ws.icon(forFile: url.path)
}()

private struct SlackIcon: View {
    let size: CGFloat
    var body: some View { Image(nsImage: slackIcon).resizable().interpolation(.high).frame(width: size, height: size).accessibilityHidden(true) }
}

// A person's initial on a colour that stays theirs; the hue is the one the web console gives them.
private struct Avatar: View {
    let name: String, size: CGFloat
    var radius: CGFloat? // nil is a circle
    var badge: CGFloat = 0

    private var fill: Color {
        var hash: UInt32 = 2166136261
        for c in name.unicodeScalars { hash = (hash ^ c.value) &* 16777619 }
        return Color(hue: Double((hash >> 8) % 360) / 360, saturation: 0.58, brightness: 0.58)
    }

    var body: some View {
        Text(name.first.map { String($0).uppercased() } ?? "?")
            .font(.system(size: size * 0.4, weight: .semibold)).foregroundColor(.white)
            .frame(width: size, height: size)
            .background(RoundedRectangle(cornerRadius: radius ?? size / 2, style: .continuous).fill(fill))
            .overlay(Group { if badge > 0 { SlackIcon(size: badge).offset(x: badge * 0.2, y: badge * 0.16) } }, alignment: .bottomTrailing)
            .accessibilityHidden(true)
    }
}

private struct Flat: ButtonStyle {
    var fill: Color, ink: Color
    var height: CGFloat = 40, radius: CGFloat = 10, pad: CGFloat = 20, size: CGFloat = 15
    var edge: Color = .clear
    var wide = false
    func makeBody(configuration c: Configuration) -> some View {
        c.label.font(.system(size: size, weight: .semibold)).foregroundColor(ink).lineLimit(1).fixedSize()
            .padding(.horizontal, pad).frame(minWidth: height, maxWidth: wide ? .infinity : nil, minHeight: height, maxHeight: height)
            .background(RoundedRectangle(cornerRadius: radius, style: .continuous).fill(fill))
            .overlay(RoundedRectangle(cornerRadius: radius, style: .continuous).strokeBorder(edge))
            .contentShape(Rectangle()).opacity(c.isPressed ? 0.7 : 1)
    }
}

// Dragging the window by its background; the texts above let the mouse through.
private struct DragArea: NSViewRepresentable {
    final class Handle: NSView {
        override func mouseDown(with event: NSEvent) { window?.performDrag(with: event) }
        override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    }
    func makeNSView(context: Context) -> Handle { Handle() }
    func updateNSView(_ view: Handle, context: Context) {}
}

private extension View {
    func sheet(_ fill: Color, radius: CGFloat, edge: Color = Color.black.opacity(0.15)) -> some View {
        let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
        return background(ZStack { shape.fill(fill); DragArea() }).clipShape(shape).overlay(shape.strokeBorder(edge, lineWidth: 0.5).allowsHitTesting(false))
    }
}

struct AlertView: View {
    static let shownItems = 4

    let content: AlertContent
    let open: (AlertItem) -> Void
    let dismiss: ([AlertItem]) -> Void
    @Environment(\.colorScheme) private var scheme

    private var ink: Ink { Ink(scheme, content.look.accent) }
    private var shown: [AlertItem] { Array(content.items.prefix(Self.shownItems)) }
    private var only: AlertItem? { content.items.count == 1 ? content.items[0] : nil }
    private var hidden: String? {
        let n = content.items.count - Self.shownItems
        return n > 0 ? content.more.replacingOccurrences(of: "%d", with: String(n)) : nil
    }

    var body: some View {
        switch content.design {
        case "system": system
        case "bar": bar
        case "slack": slack
        case "solid": solid
        case "cards": cards
        default: call
        }
    }

    // Pieces

    private func words(_ s: String, _ size: CGFloat, _ weight: Font.Weight = .regular, _ c: Color, lines: Int = 1) -> some View {
        Text(s).font(.system(size: size, weight: weight)).foregroundColor(c).lineLimit(lines).truncationMode(.tail)
            .fixedSize(horizontal: false, vertical: true).allowsHitTesting(false)
    }

    private func clock(_ i: AlertItem, _ c: Color, _ size: CGFloat = 13) -> some View {
        Text(i.time).font(Font.system(size: size).monospacedDigit()).foregroundColor(c).fixedSize().allowsHitTesting(false)
    }

    private func heading(_ i: AlertItem, _ size: CGFloat, _ fg: Color, _ dim: Color, trailingTime: Bool = true) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            words(i.who, size, .semibold, fg).layoutPriority(1)
            words(i.place, size - 2, .regular, dim)
            if trailingTime { Spacer(minLength: 8) }
            clock(i, dim).layoutPriority(2)
        }
    }

    private func where_(_ i: AlertItem) -> String { [i.place, i.time].filter { !$0.isEmpty }.joined(separator: " · ") }

    private func acknowledge() { dismiss(shown) }

    @ViewBuilder private func openButton(_ i: AlertItem, _ style: Flat) -> some View {
        if !i.link.isEmpty { Button(content.open) { open(i) }.buttonStyle(style) }
    }

    @ViewBuilder private func openIcon(_ i: AlertItem, _ style: Flat) -> some View {
        if !i.link.isEmpty {
            Button { open(i) } label: { Image(systemName: "arrow.up.right") }.buttonStyle(style).accessibilityLabel("\(content.open): \(i.who)")
        }
    }

    // A: like one of macOS's own dialogs

    private var system: some View {
        let k = ink
        return VStack(spacing: 0) {
            HStack(alignment: .top, spacing: 18) {
                SlackIcon(size: 60)
                if let i = only {
                    VStack(alignment: .leading, spacing: 4) { heading(i, 17, k.fg, k.dim); words(i.text, 17, k.fg, lines: 8) }.padding(.top, 4)
                } else {
                    VStack(alignment: .leading, spacing: 11) {
                        ForEach(shown) { i in
                            if i.id != shown[0].id { k.line.frame(height: 1) }
                            HStack(spacing: 12) {
                                VStack(alignment: .leading, spacing: 2) { heading(i, 16, k.fg, k.dim); words(i.text, 15, k.fg, lines: 2) }
                                openIcon(i, Flat(fill: k.sub, ink: k.accent, height: 34, radius: 9, pad: 0, size: 13))
                            }
                        }
                        if let hidden = hidden { words(hidden, 13, k.dim) }
                    }
                }
            }.padding(.init(top: 22, leading: 22, bottom: 20, trailing: 24))
            k.line.frame(height: 1)
            HStack(spacing: 0) {
                Button(content.read, action: acknowledge).buttonStyle(Flat(fill: .clear, ink: k.fg, height: 52, radius: 0, size: 16, wide: true))
                if let i = only, !i.link.isEmpty {
                    k.line.frame(width: 1, height: 52)
                    openButton(i, Flat(fill: .clear, ink: k.accent, height: 52, radius: 0, size: 16, wide: true))
                }
            }
        }.frame(width: 600).sheet(k.sheet, radius: 22)
    }

    // B: who is asking comes first, like an incoming call

    private var call: some View {
        let k = ink
        return VStack(spacing: 0) {
            if let i = only {
                Avatar(name: i.who, size: 92, badge: 42).padding(.bottom, 16)
                words(i.who, 22, .semibold, k.fg)
                words(where_(i), 15, k.dim).padding(.top, 2)
                words(i.text, 18, k.fg, lines: 8).multilineTextAlignment(.center).lineSpacing(3).padding(.init(top: 18, leading: 0, bottom: 26, trailing: 0))
            } else {
                HStack(spacing: -12) {
                    ForEach(shown) { i in Avatar(name: i.who, size: 62).padding(3).background(Circle().fill(k.sheet)) }
                }.padding(.bottom, 12)
                HStack(spacing: 8) { SlackIcon(size: 30); words(content.title, 21, .semibold, k.fg) }
                VStack(spacing: 6) {
                    ForEach(shown) { i in
                        HStack(spacing: 10) {
                            VStack(alignment: .leading, spacing: 1) { heading(i, 15, k.fg, k.dim); words(i.text, 15, k.fg, lines: 2) }
                            openIcon(i, Flat(fill: k.sheet, ink: k.accent, height: 34, radius: 17, pad: 0, size: 13))
                        }.padding(.horizontal, 14).padding(.vertical, 10)
                            .background(RoundedRectangle(cornerRadius: 15, style: .continuous).fill(k.sub).allowsHitTesting(false))
                    }
                    if let hidden = hidden { words(hidden, 13, k.dim).padding(.top, 3) }
                }.padding(.init(top: 18, leading: 0, bottom: 20, trailing: 0))
            }
            VStack(spacing: 9) {
                if let i = only { openButton(i, Flat(fill: k.accent, ink: k.onAccent, height: 50, radius: 15, size: 16, wide: true)) }
                Button(content.read, action: acknowledge).buttonStyle(Flat(fill: k.sub, ink: k.fg, height: 50, radius: 15, size: 16, wide: true))
            }
        }.padding(.init(top: 32, leading: 28, bottom: 26, trailing: 28)).frame(width: 440).sheet(k.sheet, radius: 30)
    }

    // C: a black bar at the top of the screen, always dark

    private var bar: some View {
        let glass = Color.white.opacity(0.15), dim = color("#b3b0b7"), line = Color.white.opacity(0.13)
        func row(_ i: AlertItem) -> some View {
            Group {
                Avatar(name: i.who, size: 54, badge: 27)
                VStack(alignment: .leading, spacing: 2) { heading(i, 15, .white, dim, trailingTime: false); words(i.text, 16.5, .white, lines: 2) }
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        return Group {
            if let i = only {
                HStack(spacing: 16) {
                    row(i)
                    openButton(i, Flat(fill: .white, ink: color("#151417"), height: 44, radius: 22))
                    Button(action: acknowledge) { Image(systemName: "checkmark") }.buttonStyle(Flat(fill: glass, ink: .white, height: 44, radius: 22, pad: 0)).accessibilityLabel(content.read)
                }.padding(12)
            } else {
                VStack(spacing: 10) {
                    ForEach(shown) { i in
                        HStack(spacing: 16) { row(i); openIcon(i, Flat(fill: glass, ink: .white, height: 40, radius: 20, pad: 0, size: 14)) }
                        line.frame(height: 1)
                    }
                    HStack { words(hidden ?? content.title, 14, dim); Spacer(); Button(content.read, action: acknowledge).buttonStyle(Flat(fill: .white, ink: color("#151417"), height: 42, radius: 21)) }.padding(.leading, 8)
                }.padding(14)
            }
        }.frame(width: 720).sheet(color("#151417"), radius: 34, edge: Color.white.opacity(0.18))
    }

    // D: the way Slack itself shows messages

    private var slack: some View {
        let k = ink
        return VStack(spacing: 0) {
            HStack(spacing: 11) {
                SlackIcon(size: 38)
                words("Slack", 18, .bold, .white)
                Spacer()
                words(only?.place ?? content.title, 15, .medium, lilac)
            }.padding(.horizontal, 20).frame(height: 62).background(ZStack { aubergine; DragArea() })
            VStack(alignment: .leading, spacing: 18) {
                ForEach(shown) { i in
                    HStack(alignment: .top, spacing: 14) {
                        Avatar(name: i.who, size: 48, radius: 10)
                        VStack(alignment: .leading, spacing: 2) { heading(i, 17, k.fg, k.dim, trailingTime: false); words(i.text, 17, k.fg, lines: only == nil ? 3 : 8) }
                            .frame(maxWidth: .infinity, alignment: .leading)
                        if only == nil { openIcon(i, Flat(fill: .clear, ink: k.dim, height: 38, radius: 9, pad: 0, size: 13, edge: k.line)) }
                    }
                }
            }.padding(.init(top: 22, leading: 20, bottom: 20, trailing: 20))
            HStack(spacing: 10) {
                if let hidden = hidden { words(hidden, 14, k.dim) }
                Spacer()
                Button(content.read, action: acknowledge).buttonStyle(Flat(fill: .clear, ink: k.fg, height: 42, radius: 9, edge: k.line))
                if let i = only { openButton(i, Flat(fill: color("#007a5a"), ink: .white, height: 42, radius: 9)) }
            }.padding(.init(top: 0, leading: 20, bottom: 20, trailing: 20))
        }.frame(width: 610).sheet(k.sheet, radius: 15)
    }

    // E: one block of Slack's purple with the message in large type, always the same colours

    private var solid: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 13) {
                SlackIcon(size: 48)
                if let i = only { heading(i, 18, .white, lilac) } else { words(content.title, 20, .semibold, .white); Spacer() }
            }.padding(.bottom, 18)
            if let i = only {
                words(i.text, i.text.count > 70 ? 20 : 28, .semibold, .white, lines: 7).lineSpacing(4).padding(.bottom, 28)
            } else {
                VStack(alignment: .leading, spacing: 17) {
                    ForEach(shown) { i in
                        HStack(spacing: 14) {
                            VStack(alignment: .leading, spacing: 2) { words(i.who + " · " + where_(i), 14.5, lilac); words(i.text, 19, .semibold, .white, lines: 2) }
                                .frame(maxWidth: .infinity, alignment: .leading)
                            openIcon(i, Flat(fill: Color.white.opacity(0.16), ink: .white, height: 40, radius: 12, pad: 0, size: 14))
                        }
                    }
                    if let hidden = hidden { words(hidden, 14, lilac) }
                }.padding(.bottom, 26)
            }
            HStack(spacing: 10) {
                if let i = only { openButton(i, Flat(fill: .white, ink: aubergine, height: 50, radius: 14, size: 16, wide: true)) }
                Button(content.read, action: acknowledge).buttonStyle(Flat(fill: Color.white.opacity(0.17), ink: .white, height: 50, radius: 14, pad: 28, size: 16, wide: only.map { $0.link.isEmpty } ?? true))
            }
        }.padding(.init(top: 26, leading: 30, bottom: 26, trailing: 30)).frame(width: 640).sheet(aubergine, radius: 26, edge: Color.white.opacity(0.16))
    }

    // F: a card per message, each handled on its own

    private var cards: some View {
        let k = ink
        return VStack(spacing: 12) {
            ForEach(shown) { i in
                HStack(alignment: .top, spacing: 15) {
                    Avatar(name: i.who, size: 50, radius: 15, badge: 27)
                    VStack(alignment: .leading, spacing: 3) {
                        heading(i, 16.5, k.fg, k.dim)
                        words(i.text, 16.5, k.fg, lines: only == nil ? 4 : 8)
                        HStack(spacing: 8) {
                            openButton(i, Flat(fill: k.accent, ink: k.onAccent, height: 36, pad: 15, size: 14))
                            Button(content.read) { dismiss([i]) }.buttonStyle(Flat(fill: k.sub, ink: k.fg, height: 36, pad: 15, size: 14))
                        }.padding(.top, 10)
                    }
                }.padding(18).frame(width: 460).sheet(k.sheet, radius: 20)
            }
            if only == nil {
                HStack(spacing: 14) {
                    if let hidden = hidden { words(hidden, 14, k.fg) }
                    Button(content.readAll, action: acknowledge).buttonStyle(Flat(fill: k.fg, ink: k.sheet, height: 36, radius: 18, pad: 18, size: 14))
                }.padding(.leading, hidden == nil ? 0 : 16).background(Capsule().fill(k.sheet).opacity(hidden == nil ? 0 : 1))
            }
        }
    }

    private func words(_ s: String, _ size: CGFloat, _ c: Color, lines: Int = 1) -> some View { words(s, size, .regular, c, lines: lines) }
}
