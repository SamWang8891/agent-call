#!/usr/bin/env swift
// Renders the app icon and the CallKit template glyph from an SF Symbol.
// Run on a Mac from the repo root:  swift ios/tools/render_icons.swift
// Output (committed): ios/AgentCall/Resources/Assets.xcassets/{AppIcon.appiconset,CallKitIcon.imageset}
import AppKit

let symbolName = "bell.and.waves.left.and.right.fill"
let root = URL(fileURLWithPath: CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "ios/AgentCall/Resources/Assets.xcassets")

func symbolImage(pointSize: CGFloat, color: NSColor) -> NSImage {
    guard let base = NSImage(systemSymbolName: symbolName, accessibilityDescription: nil) else {
        fatalError("SF Symbol \(symbolName) not available")
    }
    let config = NSImage.SymbolConfiguration(pointSize: pointSize, weight: .semibold)
        .applying(NSImage.SymbolConfiguration(paletteColors: [color]))
    guard let image = base.withSymbolConfiguration(config) else { fatalError("symbol config failed") }
    return image
}

/// Draws into an exact pixel-sized bitmap (no Retina scaling surprises).
/// `opaque` writes an RGB PNG without an alpha channel (required for app icons).
func renderPNG(pixels: Int, opaque: Bool, draw: (CGRect) -> Void) -> Data {
    let alphaInfo: CGImageAlphaInfo = opaque ? .noneSkipLast : .premultipliedLast
    guard let space = CGColorSpace(name: CGColorSpace.sRGB),
          let ctx = CGContext(data: nil, width: pixels, height: pixels, bitsPerComponent: 8,
                              bytesPerRow: 0, space: space, bitmapInfo: alphaInfo.rawValue)
    else { fatalError("bitmap context failed") }
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(cgContext: ctx, flipped: false)
    draw(CGRect(x: 0, y: 0, width: pixels, height: pixels))
    NSGraphicsContext.restoreGraphicsState()
    guard let image = ctx.makeImage() else { fatalError("makeImage failed") }
    let data = NSMutableData()
    guard let dest = CGImageDestinationCreateWithData(data, "public.png" as CFString, 1, nil) else {
        fatalError("png destination failed")
    }
    CGImageDestinationAddImage(dest, image, nil)
    guard CGImageDestinationFinalize(dest) else { fatalError("png encode failed") }
    return data as Data
}

func drawCentered(_ image: NSImage, in rect: CGRect, fraction: CGFloat) {
    let maxSide = rect.width * fraction
    let scale = min(maxSide / image.size.width, maxSide / image.size.height)
    let size = NSSize(width: image.size.width * scale, height: image.size.height * scale)
    let origin = NSPoint(x: rect.midX - size.width / 2, y: rect.midY - size.height / 2)
    image.draw(in: NSRect(origin: origin, size: size))
}

func write(_ data: Data, _ path: String) {
    let url = root.appendingPathComponent(path)
    try! FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
    try! data.write(to: url)
    print("wrote \(url.path)")
}

// App icon: opaque 1024 px, warm orange background, white glyph.
let appIcon = renderPNG(pixels: 1024, opaque: true) { rect in
    NSColor(srgbRed: 1.0, green: 0.48, blue: 0.0, alpha: 1).setFill()
    rect.fill()
    drawCentered(symbolImage(pointSize: 600, color: .white), in: rect, fraction: 0.66)
}
write(appIcon, "AppIcon.appiconset/AppIcon.png")

// CallKit icon template: 40 pt square, black glyph on transparent (iOS uses the alpha only).
for scale in [1, 2, 3] {
    let px = 40 * scale
    let png = renderPNG(pixels: px, opaque: false) { rect in
        NSColor.clear.setFill()
        rect.fill()
        drawCentered(symbolImage(pointSize: CGFloat(px), color: .black), in: rect, fraction: 0.8)
    }
    write(png, "CallKitIcon.imageset/CallKitIcon@\(scale)x.png")
}
