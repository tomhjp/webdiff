import Foundation
import SwiftProtobuf
import SwiftUI
import Testing
@testable import WebdiffKit
@testable import WebdiffProto

@Test func diffLineRoundTrip() throws {
    var line = HubDiffLine()
    line.kind = .add
    line.newLine = 12
    var run = HubRun()
    run.text = "fmt.Println(\"new\")"
    run.style.fg.indexed = 2
    line.code.runs = [run]
    let data = try line.serializedData()
    let back = try HubDiffLine(serializedBytes: data)
    #expect(back == line)
}

@Test func palette() {
    let p = TerminalPalette.standard
    #expect(p.rgb(indexed: 1) == 0xc23621)
    #expect(p.rgb(indexed: 16) == 0x000000)
    #expect(p.rgb(indexed: 231) == 0xffffff)
    #expect(p.rgb(indexed: 196) == 0xff0000)
    #expect(p.rgb(indexed: 232) == 0x080808)
    var c = HubColor()
    #expect(p.rgb(c) == nil)
    c.rgb = 0x123456
    #expect(p.rgb(c) == 0x123456)
}

@Test func attributedText() {
    var line = HubStyledLine()
    var a = HubRun()
    a.text = "plain "
    var b = HubRun()
    b.text = "red"
    b.style.fg.indexed = 1
    b.style.bold = true
    line.runs = [a, b]
    let s = StyledText().attributed(line)
    #expect(String(s.characters) == "plain red")
    #expect(StyledText.plain(line) == "plain red")
}

/// sampleDiff returns a diff view with one file.
func sampleDiff() -> HubDiffView {
    var v = HubDiffView()
    v.heading.title = "proj"
    v.heading.branch = "tomhjp/feat"
    v.heading.displayPath = "~/ai/wt/proj/feat"
    v.heading.stats.files = 1
    v.heading.stats.insertions = 1
    v.heading.stats.deletions = 1
    var f = HubFileDiff()
    f.path = "a.txt"
    f.heading = "a.txt"
    f.added = 1
    f.removed = 1
    for (kind, old, new, text) in [
        (HubDiffLineKind.context, 1, 1, " one"),
        (.delete, 2, 0, "-two"),
        (.add, 0, 2, "+two changed"),
    ] {
        var l = HubDiffLine()
        l.kind = kind
        l.oldLine = Int32(old)
        l.newLine = Int32(new)
        var r = HubRun()
        r.text = text
        if kind == .add {
            r.style.fg.indexed = 2
        } else if kind == .delete {
            r.style.fg.indexed = 1
        }
        l.code.runs = [r]
        f.lines.append(l)
    }
    v.files = [f]
    return v
}

/// snapshotDir is where the snapshot tests write their PNG files. Set
/// WEBDIFF_SNAPSHOTS to keep them.
func snapshotDir() -> URL {
    if let d = ProcessInfo.processInfo.environment["WEBDIFF_SNAPSHOTS"] {
        return URL(fileURLWithPath: d)
    }
    return FileManager.default.temporaryDirectory
}

@MainActor
func writePNG<V: View>(_ view: V, width: CGFloat, name: String) throws {
    let renderer = ImageRenderer(content: view.frame(width: width).environment(HubModel(hubURL: "http://127.0.0.1:1")))
    renderer.scale = 2
    #if os(macOS)
    guard let image = renderer.nsImage, let tiff = image.tiffRepresentation,
          let rep = NSBitmapImageRep(data: tiff), let png = rep.representation(using: .png, properties: [:])
    else {
        Issue.record("no image")
        return
    }
    try FileManager.default.createDirectory(at: snapshotDir(), withIntermediateDirectories: true)
    try png.write(to: snapshotDir().appendingPathComponent(name + ".png"))
    #endif
}

@MainActor
@Test func snapshotSample() throws {
    let v = sampleDiff()
    try writePNG(
        VStack(alignment: .leading) {
            DiffHeader(view: v)
            FileDiffView(file: v.files[0], styled: StyledText())
        }
        .background(Color(rgb: TerminalPalette.standard.background))
        .foregroundStyle(Color(rgb: TerminalPalette.standard.foreground)),
        width: 600, name: "sample-diff")
}

/// snapshotReal renders a diff view that `wdd ctl diff -dump` wrote,
/// if WEBDIFF_SAMPLE_DIFF names the file.
@MainActor
@Test func snapshotReal() throws {
    guard let path = ProcessInfo.processInfo.environment["WEBDIFF_SAMPLE_DIFF"] else { return }
    let v = try HubDiffView(serializedBytes: Data(contentsOf: URL(fileURLWithPath: path)))
    for (i, f) in v.files.enumerated() {
        var short = f
        short.lines = Array(f.lines.prefix(40))
        try writePNG(
            FileDiffView(file: short, styled: StyledText())
                .background(Color(rgb: TerminalPalette.standard.background))
                .foregroundStyle(Color(rgb: TerminalPalette.standard.foreground)),
            width: 900, name: "real-diff-\(i)")
    }
}

@Test func openOnlyWebURLs() {
    for (s, ok) in [
        ("https://github.com/tailscale/tailscale/pull/1", true),
        ("http://example.com/", true),
        ("HTTPS://example.com/", true),
        ("vscode://file/etc/passwd", false),
        ("zed://file/tmp", false),
        ("file:///etc/passwd", false),
        ("x-apple.systempreferences:com.apple.preference", false),
        ("https:///no-host", false),
    ] {
        let url = URL(string: s)!
        #expect(RootView.canOpen(url) == ok, "\(s)")
    }
}
