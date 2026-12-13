// Lays out the install window of the DMG, without scripting Finder (which would
// need the Automation permission). Used by package-dmg.sh.
//
//   dmg-layout background <out.png> <scale>   draws the window background
//   dmg-layout dsstore <mounted volume>       writes the volume's .DS_Store
//
// The background shows the app on the left, an arrow, and a drop zone around
// the Applications shortcut on the right, with one line saying what to do.
// The .DS_Store opens the window in icon view at that size, with no toolbar or
// sidebar, and places the two icons on the art. It refers to the background
// at .background/background.tiff by alias and by bookmark, as Finder does.
import AppKit

// Window content size and icon centres, in points from the top left.
let windowSize = CGSize(width: 660, height: 400)
// The art is drawn on a larger canvas, anchored top left like Finder draws it,
// so a window opened bigger (with tabs set to "Always", Finder opens every
// folder at its tab size) shows more of the dark background, not white.
let canvasSize = CGSize(width: 1400, height: 900)
let appCenter = CGPoint(x: 180, y: 178)
let appsCenter = CGPoint(x: 480, y: 178)
let iconSize: CGFloat = 128
let windowOrigin = CGPoint(x: 240, y: 180) // where the window opens on screen
let backgroundPath = ".background/background.tiff"
// The Applications shortcut is named with one space, so Finder shows no label
// under it: Finder draws labels dark on any picture background and has no
// setting for their colour. The art draws "Applications" in white instead.
// package-dmg.sh creates the shortcut under this name.
let appsLinkName = " "

func fail(_ message: String) -> Never {
    FileHandle.standardError.write((message + "\n").data(using: .utf8)!)
    exit(2)
}

// MARK: - Background

func srgb(_ hex: UInt32, _ alpha: CGFloat = 1) -> CGColor {
    CGColor(srgbRed: CGFloat((hex >> 16) & 0xff) / 255, green: CGFloat((hex >> 8) & 0xff) / 255,
            blue: CGFloat(hex & 0xff) / 255, alpha: alpha)
}

func drawBackground(scale: CGFloat) -> Data {
    let px = (w: Int(canvasSize.width * scale), h: Int(canvasSize.height * scale))
    guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px.w, pixelsHigh: px.h, bitsPerSample: 8,
                                     samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
                                     bytesPerRow: 0, bitsPerPixel: 0),
          let ns = NSGraphicsContext(bitmapImageRep: rep) else { fail("cannot create a bitmap") }
    rep.size = canvasSize // points, so the TIFF carries the right DPI for each scale
    let cg = ns.cgContext
    // Top-left origin, in points.
    cg.translateBy(x: 0, y: CGFloat(px.h))
    cg.scaleBy(x: scale, y: -scale)
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(cgContext: cg, flipped: true)
    let space = CGColorSpace(name: CGColorSpace.sRGB)!

    // Base: the app icon's dark slate, lighter at the top.
    let base = CGGradient(colorsSpace: space, colors: [srgb(0x24262d), srgb(0x141519)] as CFArray, locations: [0, 1])!
    cg.drawLinearGradient(base, start: .zero, end: CGPoint(x: 0, y: windowSize.height), options: [.drawsAfterEndLocation])

    // Soft green light behind the app, as in the icon.
    let glow = CGGradient(colorsSpace: space, colors: [srgb(0x7ee2a8, 0.16), srgb(0x7ee2a8, 0)] as CFArray, locations: [0, 1])!
    cg.drawRadialGradient(glow, startCenter: appCenter, startRadius: 0, endCenter: appCenter, endRadius: 150, options: [])

    // Drop zone around Applications: a dashed rounded rectangle that holds the
    // icon and its label.
    let zone = CGRect(x: appsCenter.x - 92, y: appsCenter.y - 90, width: 184, height: 196)
    let zonePath = CGPath(roundedRect: zone, cornerWidth: 26, cornerHeight: 26, transform: nil)
    cg.addPath(zonePath)
    cg.setFillColor(srgb(0xffffff, 0.035))
    cg.fillPath()
    cg.addPath(zonePath)
    cg.setStrokeColor(srgb(0xffffff, 0.22))
    cg.setLineWidth(1.5)
    cg.setLineDash(phase: 0, lengths: [7, 6])
    cg.strokePath()
    cg.setLineDash(phase: 0, lengths: [])

    // Arrow from the app to the drop zone, fading in from the app's side.
    let y = appCenter.y
    let x0 = appCenter.x + iconSize / 2 + 18, x1 = zone.minX - 16
    cg.saveGState()
    let shaft = CGMutablePath()
    shaft.move(to: CGPoint(x: x0, y: y))
    shaft.addLine(to: CGPoint(x: x1 - 2, y: y))
    let head = CGMutablePath()
    head.move(to: CGPoint(x: x1 - 13, y: y - 12))
    head.addLine(to: CGPoint(x: x1, y: y))
    head.addLine(to: CGPoint(x: x1 - 13, y: y + 12))
    cg.addPath(shaft)
    cg.addPath(head)
    cg.setLineWidth(4)
    cg.setLineCap(.round)
    cg.setLineJoin(.round)
    cg.replacePathWithStrokedPath()
    cg.clip()
    let arrow = CGGradient(colorsSpace: space, colors: [srgb(0x58d08f, 0.15), srgb(0x8eeeb6, 1)] as CFArray, locations: [0, 1])!
    cg.drawLinearGradient(arrow, start: CGPoint(x: x0, y: y), end: CGPoint(x: x1, y: y), options: [])
    cg.restoreGState()

    // The instruction, under the icons and their labels.
    func line(_ text: String, size: CGFloat, weight: NSFont.Weight, alpha: CGFloat, top: CGFloat,
              centerX: CGFloat = windowSize.width / 2, width: CGFloat = windowSize.width) {
        let style = NSMutableParagraphStyle()
        style.alignment = .center
        let attrs: [NSAttributedString.Key: Any] = [
            .font: NSFont.systemFont(ofSize: size, weight: weight),
            .foregroundColor: NSColor(srgbRed: 1, green: 1, blue: 1, alpha: alpha),
            .paragraphStyle: style,
        ]
        NSAttributedString(string: text, attributes: attrs)
            .draw(in: CGRect(x: centerX - width / 2, y: top, width: width, height: size * 1.6))
    }
    // Where Finder would put the shortcut's label.
    line("Applications", size: 13, weight: .regular, alpha: 1, top: appsCenter.y + iconSize / 2 + 9,
         centerX: appsCenter.x, width: 170)
    line("Drag Termvim to the Applications folder", size: 17, weight: .semibold, alpha: 1, top: 318)
    line("Then open Termvim from Applications, Launchpad or Spotlight.", size: 12.5, weight: .regular, alpha: 1, top: 346)

    NSGraphicsContext.restoreGraphicsState()
    guard let png = rep.representation(using: .png, properties: [:]) else { fail("cannot encode PNG") }
    return png
}

// MARK: - .DS_Store
//
// The format: a buddy-allocated file ("Bud1") holding one B-tree ("DSDB") of
// records keyed by file name and a four-character code. This writes a tree of
// one leaf, which is plenty for a handful of records.

struct Writer {
    var data = Data()
    mutating func u8(_ v: UInt8) { data.append(v) }
    mutating func u16(_ v: UInt16) { withUnsafeBytes(of: v.bigEndian) { data.append(contentsOf: $0) } }
    mutating func i16(_ v: Int16) { u16(UInt16(bitPattern: v)) }
    mutating func u32(_ v: UInt32) { withUnsafeBytes(of: v.bigEndian) { data.append(contentsOf: $0) } }
    mutating func u64(_ v: UInt64) { withUnsafeBytes(of: v.bigEndian) { data.append(contentsOf: $0) } }
    mutating func code(_ s: String) {
        let b = Array(s.utf8)
        precondition(b.count == 4, "four-character code: \(s)")
        data.append(contentsOf: b)
    }
    mutating func bytes(_ d: Data) { data.append(d) }
    mutating func pad(to size: Int) { if data.count < size { data.append(Data(count: size - data.count)) } }
}

enum Value {
    case long(UInt32), type(String), blob(Data)
}

struct Record {
    let name: String, code: String, value: Value
    func encode(into w: inout Writer) {
        let utf16 = Array(name.utf16)
        w.u32(UInt32(utf16.count))
        for c in utf16 { w.u16(c) }
        w.code(code)
        switch value {
        case .long(let v): w.code("long"); w.u32(v)
        case .type(let t): w.code("type"); w.code(t)
        case .blob(let d): w.code("blob"); w.u32(UInt32(d.count)); w.bytes(d)
        }
    }
}

/// The buddy allocator: blocks are powers of two, aligned to their size.
struct Buddy {
    var free: [[UInt32]] = Array(repeating: [], count: 32)
    init() { free[31] = [0] }
    mutating func allocate(width: Int) -> UInt32 {
        var k = width
        while k < 32 && free[k].isEmpty { k += 1 }
        precondition(k < 32, "allocator full")
        let offset = free[k].removeFirst()
        while k > width {
            k -= 1
            free[k].append(offset + (1 << k)) // the upper buddy stays free
            free[k].sort()
        }
        return offset
    }
}

func dsStore(_ records: [Record]) -> Data {
    let sorted = records.sorted {
        let a = $0.name.lowercased(), b = $1.name.lowercased()
        return a != b ? a < b : Array($0.code.utf8).lexicographicallyPrecedes(Array($1.code.utf8))
    }
    var leaf = Writer()
    leaf.u32(0) // a leaf: no rightmost child
    leaf.u32(UInt32(sorted.count))
    for r in sorted { r.encode(into: &leaf) }
    precondition(leaf.data.count <= 4096, "records do not fit one node")

    var buddy = Buddy()
    _ = buddy.allocate(width: 5)                  // the 32-byte header
    let rootOffset = buddy.allocate(width: 11)    // block 0: the allocator's root block
    let masterOffset = buddy.allocate(width: 5)   // block 1: the DSDB master block
    let leafOffset = buddy.allocate(width: 12)    // block 2: the one B-tree node
    let addresses = [rootOffset | 11, masterOffset | 5, leafOffset | 12]

    var master = Writer()
    master.u32(2)                     // root node: block 2
    master.u32(0)                     // internal levels
    master.u32(UInt32(sorted.count))  // records
    master.u32(1)                     // nodes
    master.u32(0x1000)                // page size

    var root = Writer()
    root.u32(UInt32(addresses.count))
    root.u32(0)
    for a in addresses { root.u32(a) }
    for _ in addresses.count..<256 { root.u32(0) } // the table is padded to 256 entries
    root.u32(1)                                     // table of contents
    root.u8(4); root.code("DSDB"); root.u32(1)
    for list in buddy.free {
        root.u32(UInt32(list.count))
        for o in list { root.u32(o) }
    }
    precondition(root.data.count <= 2048, "root block overflow")

    // Allocator offsets are relative to byte 4 of the file.
    var file = Writer()
    file.u32(1)
    file.code("Bud1")
    file.u32(rootOffset); file.u32(2048); file.u32(rootOffset)
    file.bytes(Data(count: 16))
    func put(_ block: Data, at offset: UInt32) {
        file.pad(to: Int(offset) + 4)
        file.data.replaceSubrange(Int(offset) + 4 ..< min(file.data.count, Int(offset) + 4 + block.count), with: block)
    }
    put(master.data, at: masterOffset)
    put(root.data, at: rootOffset)
    put(leaf.data, at: leafOffset)
    file.pad(to: Int(leafOffset) + 4 + 4096)
    return file.data
}

// MARK: - Alias (version 2), as Finder stores it for the background picture

let macEpoch = Date(timeIntervalSince1970: -2_082_844_800) // 1904-01-01 UTC

func fileID(_ path: String) -> UInt32 {
    var st = stat()
    guard lstat(path, &st) == 0 else { fail("cannot stat \(path)") }
    return UInt32(truncatingIfNeeded: st.st_ino) // on HFS+ the inode is the catalog node ID
}

func creationDate(_ path: String) -> Date {
    let values = try? URL(fileURLWithPath: path).resourceValues(forKeys: [.creationDateKey])
    guard let date = values?.creationDate else { fail("no creation date for \(path)") }
    return date
}

func pascal(_ s: String, field: Int, into w: inout Writer) {
    let b = Array(s.replacingOccurrences(of: ":", with: "/").utf8.prefix(field - 1))
    w.u8(UInt8(b.count))
    w.bytes(Data(b))
    w.bytes(Data(count: field - 1 - b.count))
}

func alias(volume: String, volumeName: String, relativePath: String) -> Data {
    let target = (volume as NSString).appendingPathComponent(relativePath)
    let parent = (target as NSString).deletingLastPathComponent
    let fileName = (relativePath as NSString).lastPathComponent
    let folderName = (parent as NSString).lastPathComponent
    let volDate = creationDate(volume).timeIntervalSince(macEpoch)
    let fileDate = creationDate(target).timeIntervalSince(macEpoch)

    var w = Writer()
    w.u32(0)            // application
    w.u16(0)            // record size, set below
    w.u16(2)            // version
    w.u16(0)            // kind: file
    pascal(volumeName, field: 28, into: &w)
    w.u32(UInt32(volDate))
    w.data.append(contentsOf: Array("H+".utf8))
    w.u16(0)            // disk type: fixed
    w.u32(fileID(parent))
    pascal(fileName, field: 64, into: &w)
    w.u32(fileID(target))
    w.u32(UInt32(fileDate))
    w.u32(0); w.u32(0)  // creator and type
    w.i16(-1); w.i16(-1) // levels from and to
    w.u32(0)            // volume attributes
    w.u16(0)            // file system ID
    w.bytes(Data(count: 10))

    func tag(_ t: Int16, _ d: Data) {
        w.i16(t); w.u16(UInt16(d.count)); w.bytes(d)
        if d.count % 2 == 1 { w.u8(0) }
    }
    func utf16(_ s: String) -> Data {
        var t = Writer()
        let units = Array(s.replacingOccurrences(of: ":", with: "/").utf16)
        t.u16(UInt16(units.count))
        for u in units { t.u16(u) }
        return t.data
    }
    tag(0, Data(folderName.replacingOccurrences(of: ":", with: "/").utf8))   // parent folder name
    var dates = Writer()
    dates.u64(UInt64(volDate * 65536))
    tag(16, dates.data)                                                      // volume creation, high resolution
    dates = Writer()
    dates.u64(UInt64(fileDate * 65536))
    tag(17, dates.data)                                                      // file creation, high resolution
    var cnids = Writer()                                                     // IDs of the folders on the way
    var components = (relativePath as NSString).pathComponents.dropLast()
    var walk = volume
    while let c = components.first {
        components.removeFirst()
        walk = (walk as NSString).appendingPathComponent(c)
        cnids.u32(fileID(walk))
    }
    tag(1, cnids.data)
    let carbon = volumeName + ":" + (relativePath as NSString).pathComponents
        .map { $0.replacingOccurrences(of: ":", with: "/") }.joined(separator: ":")
    tag(2, Data(carbon.utf8))                                                // Carbon path
    tag(14, utf16(fileName))                                                 // file name
    tag(15, utf16(volumeName))                                               // volume name
    tag(18, Data(("/" + relativePath).utf8))                                 // path on the volume
    tag(19, Data(("/Volumes/" + volumeName).utf8))                           // where it is usually mounted
    w.i16(-1); w.u16(0)

    let size = UInt16(w.data.count)
    w.data[4] = UInt8(size >> 8)
    w.data[5] = UInt8(size & 0xff)
    return w.data
}

func plist(_ object: [String: Any]) -> Data {
    do { return try PropertyListSerialization.data(fromPropertyList: object, format: .binary, options: 0) }
    catch { fail("cannot encode plist: \(error)") }
}

func iconLocation(_ p: CGPoint) -> Data {
    var w = Writer()
    w.u32(UInt32(p.x)); w.u32(UInt32(p.y))
    w.u32(0xffff_ffff); w.u32(0xffff_0000)
    return w.data
}

func writeDSStore(volume: String) {
    guard let volumeName = try? URL(fileURLWithPath: volume).resourceValues(forKeys: [.volumeNameKey]).volumeName
    else { fail("cannot read the volume name of \(volume)") }
    let background = URL(fileURLWithPath: volume).appendingPathComponent(backgroundPath)
    guard FileManager.default.fileExists(atPath: background.path) else { fail("missing \(background.path)") }
    guard let bookmark = try? background.bookmarkData(options: [], includingResourceValuesForKeys: nil, relativeTo: nil)
    else { fail("cannot make a bookmark to \(background.path)") }

    let x = Int(windowOrigin.x), y = Int(windowOrigin.y)
    // Finder's bounds include the title bar (32 pt with no toolbar).
    let w = Int(windowSize.width), h = Int(windowSize.height) + 32
    let window: [String: Any] = [
        "WindowBounds": "{{\(x), \(y)}, {\(w), \(h)}}",
        "ShowToolbar": false, "ShowStatusBar": false, "ShowTabView": false,
        "ShowSidebar": false, "ContainerShowSidebar": false,
    ]
    let view: [String: Any] = [
        "viewOptionsVersion": 1,
        "backgroundType": 2, // picture
        "backgroundImageAlias": alias(volume: volume, volumeName: volumeName, relativePath: backgroundPath),
        "backgroundColorRed": 1.0, "backgroundColorGreen": 1.0, "backgroundColorBlue": 1.0,
        "iconSize": Double(iconSize), "textSize": 13.0, "gridSpacing": 100.0,
        "gridOffsetX": 0.0, "gridOffsetY": 0.0, "arrangeBy": "none",
        "labelOnBottom": true, "showItemInfo": false, "showIconPreview": true,
        "scrollPositionX": 0.0, "scrollPositionY": 0.0,
    ]
    let records = [
        Record(name: ".", code: "bwsp", value: .blob(plist(window))),
        Record(name: ".", code: "icvp", value: .blob(plist(view))),
        Record(name: ".", code: "pBBk", value: .blob(bookmark)),
        Record(name: ".", code: "vSrn", value: .long(1)),
        Record(name: ".", code: "vstl", value: .type("icnv")),
        Record(name: "Termvim.app", code: "Iloc", value: .blob(iconLocation(appCenter))),
        Record(name: appsLinkName, code: "Iloc", value: .blob(iconLocation(appsCenter))),
    ]
    let out = URL(fileURLWithPath: volume).appendingPathComponent(".DS_Store")
    do { try dsStore(records).write(to: out) } catch { fail("cannot write \(out.path): \(error.localizedDescription)") }
}

// MARK: - Main

let args = CommandLine.arguments
switch (args.count, args.count > 1 ? args[1] : "") {
case (4, "background"):
    guard let scale = Double(args[3]), scale > 0 else { fail("bad scale \(args[3])") }
    do { try drawBackground(scale: scale).write(to: URL(fileURLWithPath: args[2])) }
    catch { fail("cannot write \(args[2]): \(error.localizedDescription)") }
case (3, "dsstore"):
    writeDSStore(volume: args[2])
default:
    fail("usage: dmg-layout background <out.png> <scale> | dmg-layout dsstore <mounted volume>")
}
