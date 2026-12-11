import AppKit

// Draws the notifier's app icon (a reply arrow with an amber "reviewed" check) at 1024x1024 on the macOS icon grid:
// an 824pt body with a 100pt margin. Usage: swift icon.swift <out.png>
let S: CGFloat = 1024
let body = NSRect(x: 100, y: 100, width: 824, height: 824)
func rgb(_ h: UInt32, _ a: CGFloat = 1) -> NSColor {
    NSColor(srgbRed: CGFloat((h >> 16) & 0xff) / 255, green: CGFloat((h >> 8) & 0xff) / 255, blue: CGFloat(h & 0xff) / 255, alpha: a)
}
func squircle() -> NSBezierPath { NSBezierPath(roundedRect: body, xRadius: 186, yRadius: 186) }

func base(_ top: UInt32, _ bottom: UInt32, glow: UInt32, glowAt: NSPoint) {
    let ctx = NSGraphicsContext.current!.cgContext
    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0, height: -10), blur: 24, color: NSColor(white: 0, alpha: 0.28).cgColor)
    rgb(bottom).setFill(); squircle().fill()
    ctx.restoreGState()
    ctx.saveGState(); squircle().addClip()
    NSGradient(colors: [rgb(top), rgb(bottom)])!.draw(in: body, angle: -90)
    NSGradient(colors: [rgb(glow, 0.55), rgb(glow, 0)])!.draw(fromCenter: glowAt, radius: 0, toCenter: glowAt, radius: 560, options: [])
    // inner top rim light
    NSGradient(colors: [NSColor(white: 1, alpha: 0.14), NSColor(white: 1, alpha: 0)])!
        .draw(in: NSRect(x: 100, y: 700, width: 824, height: 224), angle: -90)
    ctx.restoreGState()
}

func poly(_ pts: [NSPoint]) -> NSBezierPath {
    let p = NSBezierPath(); p.move(to: pts[0]); pts.dropFirst().forEach { p.line(to: $0) }; p.close(); return p
}

// C: a reply arrow sweeping up and over, with a "reviewed" check badge
func conceptCv(badge: UInt32, ink: UInt32) {
    base(0x10B981, 0x064E3B, glow: 0xA7F3D0, glowAt: NSPoint(x: 300, y: 840))
    let ctx = NSGraphicsContext.current!.cgContext
    // shaft: a quarter-ish arc from bottom-left rising to the right
    let p0 = NSPoint(x: 300, y: 330), c1 = NSPoint(x: 300, y: 600), c2 = NSPoint(x: 430, y: 660), p1 = NSPoint(x: 600, y: 660)
    let shaft = NSBezierPath(); shaft.move(to: p0); shaft.curve(to: p1, controlPoint1: c1, controlPoint2: c2)
    shaft.lineWidth = 104; shaft.lineCapStyle = .round
    // head: tangent at p1 is (p1 - c2); triangle with its base centred on p1
    let dx = p1.x - c2.x, dy = p1.y - c2.y, len = (dx*dx + dy*dy).squareRoot()
    let ux = dx/len, uy = dy/len, nx = -uy, ny = ux
    let half: CGFloat = 150, ahead: CGFloat = 190, back: CGFloat = 10
    let tip = NSPoint(x: p1.x + ux*ahead, y: p1.y + uy*ahead)
    let b1 = NSPoint(x: p1.x - ux*back + nx*half, y: p1.y - uy*back + ny*half)
    let b2 = NSPoint(x: p1.x - ux*back - nx*half, y: p1.y - uy*back - ny*half)
    let head = poly([tip, b1, b2]); head.lineWidth = 36; head.lineJoinStyle = .round
    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0, height: -14), blur: 30, color: NSColor(white: 0, alpha: 0.28).cgColor)
    ctx.beginTransparencyLayer(auxiliaryInfo: nil)
    rgb(0xFFFFFF).setStroke(); rgb(0xFFFFFF).setFill()
    shaft.stroke(); head.fill(); head.stroke()
    ctx.endTransparencyLayer()
    ctx.restoreGState()
    // badge with a ring cut out of the background so it never merges with the arrow
    let center = NSPoint(x: 690, y: 330), r: CGFloat = 118
    let ring = NSBezierPath(ovalIn: NSRect(x: center.x - r - 22, y: center.y - r - 22, width: 2*(r+22), height: 2*(r+22)))
    ctx.saveGState(); squircle().addClip()
    NSGradient(colors: [rgb(0x0E9F6E), rgb(0x075E45)])!.draw(in: ring, angle: -90)
    ctx.restoreGState()
    let dot = NSBezierPath(ovalIn: NSRect(x: center.x - r, y: center.y - r, width: 2*r, height: 2*r))
    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0, height: -8), blur: 18, color: NSColor(white: 0, alpha: 0.25).cgColor)
    rgb(badge).setFill(); dot.fill()
    ctx.restoreGState()
    let chk = NSBezierPath()
    chk.move(to: NSPoint(x: center.x - 52, y: center.y + 2))
    chk.line(to: NSPoint(x: center.x - 12, y: center.y - 40))
    chk.line(to: NSPoint(x: center.x + 58, y: center.y + 46))
    chk.lineWidth = 34; chk.lineCapStyle = .round; chk.lineJoinStyle = .round
    rgb(ink).setStroke(); chk.stroke()
}

func render(_ draw: () -> Void, _ path: String) -> NSImage {
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 1024, pixelsHigh: 1024, bitsPerSample: 8, samplesPerPixel: 4,
                               hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    rep.size = NSSize(width: S, height: S)
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    draw()
    NSGraphicsContext.restoreGraphicsState()
    try! rep.representation(using: .png, properties: [:])!.write(to: URL(fileURLWithPath: path))
    let img = NSImage(size: NSSize(width: S, height: S)); img.addRepresentation(rep); return img
}

_ = render({ conceptCv(badge: 0xFBBF24, ink: 0xFFFFFF) }, CommandLine.arguments[1])
