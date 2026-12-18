import SwiftUI
import WebdiffProto

/// TerminalPalette maps the colors of styled runs to RGB. The colors 0
/// to 15 are the theme. The default theme is the one of the web UI
/// (internal/wdd/web/assets/style.css).
public struct TerminalPalette: Sendable, Equatable {
    /// ansi are the 16 theme colors, as 0xRRGGBB.
    public var ansi: [UInt32]
    public var foreground: UInt32
    public var background: UInt32

    public static let standard = TerminalPalette(
        ansi: [
            0x000000, 0xc23621, 0x25bc24, 0xadad27, 0x492ee1, 0xd338d3, 0x33bbc8, 0xcbcccd,
            0x818383, 0xfc391f, 0x31e722, 0xeaec23, 0x5833ff, 0xf935f8, 0x14f0f0, 0xe9ebeb,
        ],
        foreground: 0xe6edf3,
        background: 0x0d1117
    )

    /// rgb returns the RGB value of an indexed color of the 256-color
    /// palette.
    public func rgb(indexed i: UInt32) -> UInt32 {
        switch i {
        case 0..<16:
            return ansi[Int(i)]
        case 16..<232:
            let n = i - 16
            let r = n / 36 * 51
            let g = n % 36 / 6 * 51
            let b = n % 6 * 51
            return r << 16 | g << 8 | b
        case 232..<256:
            let v = 8 + (i - 232) * 10
            return v << 16 | v << 8 | v
        default:
            return foreground
        }
    }

    /// rgb returns the RGB value of color, or nil for the default color.
    public func rgb(_ color: HubColor) -> UInt32? {
        switch color.value {
        case .indexed(let i):
            return rgb(indexed: i)
        case .rgb(let v):
            return v & 0xffffff
        case nil:
            return nil
        }
    }
}

extension Color {
    /// Color makes a color from 0xRRGGBB.
    public init(rgb: UInt32, opacity: Double = 1) {
        self.init(
            .sRGB,
            red: Double(rgb >> 16 & 0xff) / 255,
            green: Double(rgb >> 8 & 0xff) / 255,
            blue: Double(rgb & 0xff) / 255,
            opacity: opacity
        )
    }
}

/// StyledText converts styled lines to attributed strings.
public struct StyledText: Sendable {
    public var palette: TerminalPalette
    public var font: Font
    public var boldFont: Font
    /// size is the point size of the font.
    public var size: CGFloat

    public init(palette: TerminalPalette = .standard, size: CGFloat = 12) {
        self.palette = palette
        self.size = size
        self.font = .system(size: size, design: .monospaced)
        self.boldFont = .system(size: size, weight: .bold, design: .monospaced)
    }

    /// cellSize is the size of one character of the monospaced font,
    /// about 0.6 em wide, and one line high.
    public var cellSize: CGSize {
        CGSize(width: (size * 0.602).rounded(.up), height: (size * 1.2).rounded(.up))
    }

    /// attributed returns the text of line with its colors. The text is
    /// only text: links show as underlined text, and do nothing.
    public func attributed(_ line: HubStyledLine) -> AttributedString {
        var out = AttributedString()
        for run in line.runs {
            var a = AttributedString(run.text)
            a.font = font
            if run.hasStyle {
                let s = run.style
                let opacity = s.faint ? 0.6 : 1
                if s.hasFg, let rgb = palette.rgb(s.fg) {
                    a.foregroundColor = Color(rgb: rgb, opacity: opacity)
                } else if s.faint {
                    a.foregroundColor = Color(rgb: palette.foreground, opacity: opacity)
                }
                if s.hasBg, let rgb = palette.rgb(s.bg) {
                    a.backgroundColor = Color(rgb: rgb)
                }
                if s.bold {
                    a.font = boldFont
                }
                if s.italic {
                    a.font = (s.bold ? boldFont : font).italic()
                }
                if s.underline {
                    a.underlineStyle = .single
                }
                if s.strike {
                    a.strikethroughStyle = .single
                }
            }
            if run.hasLink {
                a.underlineStyle = .single
            }
            out.append(a)
        }
        return out
    }

    /// plain returns the text of line.
    public static func plain(_ line: HubStyledLine) -> String {
        line.runs.map(\.text).joined()
    }
}

extension View {
    /// terminalChrome gives a view with the dark background of the
    /// terminal theme a dark navigation bar and an inline title.
    public func terminalChrome() -> some View {
        #if os(iOS)
        return self
            .navigationBarTitleDisplayMode(.inline)
            .toolbarBackground(Color(rgb: TerminalPalette.standard.background), for: .navigationBar)
            .toolbarBackground(.visible, for: .navigationBar)
            .toolbarColorScheme(.dark, for: .navigationBar)
        #else
        return self
        #endif
    }
}
