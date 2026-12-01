package wdd

import (
	"fmt"
	"strings"
	"unicode"

	terminal "github.com/buildkite/terminal-to-html/v3"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// markStyle is the style of the marks that show hidden characters.
var markStyle = &hubv1.Style{
	Fg: &hubv1.Color{
		Value: &hubv1.Color_Indexed{
			Indexed: 1,
		},
	},
	Bold: true,
}

// hiddenRune reports whether r changes how text shows, or does not show:
// control characters, bidi controls, and zero-width characters. Such a
// character from the sandbox could make text look different from what
// it is (docs/split/README.md, S7).
func hiddenRune(r rune) bool {
	switch {
	case r == '\t':
		return false
	case unicode.IsControl(r):
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F, r == 0x061C:
		return true
	case r >= 0x200B && r <= 0x200D, r == 0x2060, r == 0xFEFF:
		return true
	case unicode.Is(unicode.Cf, r):
		return true
	}
	return false
}

// visibleRuns splits text into runs with style. Each hidden character
// becomes a run "<U+XXXX>" with markStyle.
func visibleRuns(text string, style *hubv1.Style, link *hubv1.Link) []*hubv1.Run {
	if !strings.ContainsFunc(text, hiddenRune) {
		return []*hubv1.Run{
			{
				Text:  text,
				Style: style,
				Link:  link,
			},
		}
	}
	var out []*hubv1.Run
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, &hubv1.Run{
				Text:  b.String(),
				Style: style,
				Link:  link,
			})
			b.Reset()
		}
	}
	for _, r := range text {
		if hiddenRune(r) {
			flush()
			out = append(out, &hubv1.Run{
				Text:  fmt.Sprintf("<U+%04X>", r),
				Style: markStyle,
			})
			continue
		}
		b.WriteRune(r)
	}
	flush()
	return out
}

// visibleText returns text with each hidden character as "<U+XXXX>".
func visibleText(text string) string {
	if !strings.ContainsFunc(text, hiddenRune) {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		if hiddenRune(r) {
			fmt.Fprintf(&b, "<U+%04X>", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func protoColor(c terminal.Color) *hubv1.Color {
	switch c.Kind {
	case terminal.ColorIndexed:
		return &hubv1.Color{
			Value: &hubv1.Color_Indexed{
				Indexed: c.Value,
			},
		}
	case terminal.ColorRGB:
		return &hubv1.Color{
			Value: &hubv1.Color_Rgb{
				Rgb: c.Value,
			},
		}
	}
	return nil
}

func protoStyle(st terminal.RunStyle) *hubv1.Style {
	if st == (terminal.RunStyle{}) {
		return nil
	}
	return &hubv1.Style{
		Fg:        protoColor(st.FG),
		Bg:        protoColor(st.BG),
		Bold:      st.Bold,
		Faint:     st.Faint,
		Italic:    st.Italic,
		Underline: st.Underline,
		Strike:    st.Strike,
	}
}

// linkFunc maps the URL of a hyperlink to a link, or nil for no link.
type linkFunc func(url string) *hubv1.Link

// noLinks drops all hyperlinks.
func noLinks(string) *hubv1.Link { return nil }

// protoLine converts a line of the terminal emulator.
func protoLine(line terminal.StyledLine, links linkFunc) *hubv1.StyledLine {
	out := &hubv1.StyledLine{}
	for _, r := range line {
		var link *hubv1.Link
		if r.Link != "" {
			link = links(r.Link)
		}
		out.Runs = append(out.Runs, visibleRuns(r.Text, protoStyle(r.Style), link)...)
	}
	return out
}

// lineText returns the text of the runs of a line.
func lineText(line terminal.StyledLine) string {
	var b strings.Builder
	for _, r := range line {
		b.WriteString(r.Text)
	}
	return b.String()
}
