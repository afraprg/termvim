// Renders an SVG to a PNG with transparency (qlmanage paints a white background,
// which left white corners on the icon). Used by make-icons.sh.
//
//   render-icon in.svg out.png <canvas px> <art px> [--shadow] [--fill RRGGBB]
//
// The art is centred on the canvas. --shadow adds the soft drop shadow macOS app
// icons carry; --fill paints the canvas first (for icons the system masks itself).
import AppKit

let args = CommandLine.arguments
func fail(_ message: String) -> Never {
    FileHandle.standardError.write((message + "\n").data(using: .utf8)!)
    exit(2)
}
guard args.count >= 5, let canvas = Int(args[3]), let art = Int(args[4]), canvas > 0, art > 0, art <= canvas else {
    fail("usage: render-icon in.svg out.png <canvas px> <art px> [--shadow] [--fill RRGGBB]")
}
guard let image = NSImage(contentsOf: URL(fileURLWithPath: args[1])) else { fail("cannot read \(args[1])") }
let shadow = args.contains("--shadow")
var fill: NSColor?
if let i = args.firstIndex(of: "--fill"), i + 1 < args.count, let v = UInt32(args[i + 1], radix: 16) {
    fill = NSColor(srgbRed: CGFloat((v >> 16) & 0xff) / 255, green: CGFloat((v >> 8) & 0xff) / 255, blue: CGFloat(v & 0xff) / 255, alpha: 1)
}

guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: canvas, pixelsHigh: canvas, bitsPerSample: 8, samplesPerPixel: 4,
                                 hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0),
      let context = NSGraphicsContext(bitmapImageRep: rep) else { fail("cannot create a \(canvas) px bitmap") }
rep.size = NSSize(width: canvas, height: canvas)
NSGraphicsContext.saveGraphicsState()
NSGraphicsContext.current = context
context.imageInterpolation = .high
if let fill {
    fill.setFill()
    NSRect(x: 0, y: 0, width: canvas, height: canvas).fill()
}
if shadow {
    let s = NSShadow()
    s.shadowColor = NSColor.black.withAlphaComponent(0.3)
    s.shadowOffset = NSSize(width: 0, height: -CGFloat(canvas) * 0.012)
    s.shadowBlurRadius = CGFloat(canvas) * 0.022
    s.set()
}
let inset = CGFloat(canvas - art) / 2
image.draw(in: NSRect(x: inset, y: inset, width: CGFloat(art), height: CGFloat(art)), from: .zero, operation: .sourceOver, fraction: 1)
NSGraphicsContext.restoreGraphicsState()
guard let png = rep.representation(using: .png, properties: [:]) else { fail("cannot encode PNG") }
do { try png.write(to: URL(fileURLWithPath: args[2])) } catch { fail("cannot write \(args[2]): \(error.localizedDescription)") }
