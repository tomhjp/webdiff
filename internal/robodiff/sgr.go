package robodiff

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ColorKind tells how to read Color.Value.
type ColorKind uint8

const (
	ColorDefault ColorKind = iota
	ColorIndexed           // Value is 0 to 255
	ColorRGB               // Value is 0xRRGGBB
)

// Color is a foreground or background color.
type Color struct {
	Kind  ColorKind
	Value uint32
}

func indexed(n uint32) Color { return Color{Kind: ColorIndexed, Value: n} }
func rgb(r, g, b uint32) Color {
	return Color{Kind: ColorRGB, Value: r<<16 | g<<8 | b}
}

// Style is the style of a run of text.
type Style struct {
	FG, BG    Color
	Bold      bool
	Faint     bool
	Italic    bool
	Underline bool
	Reverse   bool
	Strike    bool
}

// Run is text with one style. The text has no control characters
// apart from tabs.
type Run struct {
	Text  string
	Style Style
}

// StyledLine is one line of the output of git or of the pager.
type StyledLine struct {
	Runs []Run
	// Fill is the background color of an erase-line sequence (CSI K)
	// in the line, if it has one. delta uses it to paint the
	// background to the right edge.
	Fill    Color
	HasFill bool
}

// Text returns the text of the runs.
func (l StyledLine) Text() string {
	var b strings.Builder
	for _, r := range l.Runs {
		b.WriteString(r.Text)
	}
	return b.String()
}

// parseStyled reads one line of terminal output. It keeps only SGR
// sequences (CSI ... m) and the background of erase-line sequences
// (CSI ... K). It drops all other escape sequences and control
// characters. The caller compares the text with the canonical text, so
// a dropped character makes the line fall back to the canonical text.
func parseStyled(line string) StyledLine {
	var out StyledLine
	var cur Style
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			out.Runs = append(out.Runs, Run{
				Text:  text.String(),
				Style: cur,
			})
			text.Reset()
		}
	}
	i := 0
	for i < len(line) {
		c := line[i]
		if c == 0x1b {
			if i+1 < len(line) && line[i+1] == '[' {
				j := i + 2
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j >= len(line) {
					break
				}
				params := line[i+2 : j]
				switch line[j] {
				case 'm':
					flush()
					cur = applySGR(cur, params)
				case 'K':
					if params == "" || params == "0" {
						out.Fill = cur.BG
						out.HasFill = true
					}
				}
				i = j + 1
				continue
			}
			if i+1 < len(line) && line[i+1] == ']' {
				// OSC: skip to BEL or ST.
				j := i + 2
				for j < len(line) {
					if line[j] == 0x07 {
						j++
						break
					}
					if line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				i = j
				continue
			}
			i += 2
			continue
		}
		if c == '\t' || c >= 0x20 && c != 0x7f {
			// Copy whole UTF-8 sequences, and drop C1 controls.
			r, size := utf8.DecodeRuneInString(line[i:])
			switch {
			case r == utf8.RuneError && size == 1:
				text.WriteRune(utf8.RuneError)
			case r == '\t' || !unicode.IsControl(r):
				text.WriteString(line[i : i+size])
			}
			i += size
			continue
		}
		i++
	}
	flush()
	return out
}

func applySGR(st Style, params string) Style {
	if params == "" {
		return Style{}
	}
	ps := strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' })
	num := func(i int) uint32 {
		if i >= len(ps) {
			return 0
		}
		n, _ := strconv.Atoi(ps[i])
		return uint32(n)
	}
	for i := 0; i < len(ps); i++ {
		n := num(i)
		switch {
		case n == 0:
			st = Style{}
		case n == 1:
			st.Bold = true
		case n == 2:
			st.Faint = true
		case n == 3:
			st.Italic = true
		case n == 4:
			st.Underline = true
		case n == 7:
			st.Reverse = true
		case n == 9:
			st.Strike = true
		case n == 22:
			st.Bold, st.Faint = false, false
		case n == 23:
			st.Italic = false
		case n == 24:
			st.Underline = false
		case n == 27:
			st.Reverse = false
		case n == 29:
			st.Strike = false
		case n >= 30 && n <= 37:
			st.FG = indexed(n - 30)
		case n == 38 || n == 48:
			var c Color
			switch num(i + 1) {
			case 5:
				c = indexed(num(i+2) & 0xff)
				i += 2
			case 2:
				c = rgb(num(i+2)&0xff, num(i+3)&0xff, num(i+4)&0xff)
				i += 4
			default:
				i++
				continue
			}
			if n == 38 {
				st.FG = c
			} else {
				st.BG = c
			}
		case n == 39:
			st.FG = Color{}
		case n >= 40 && n <= 47:
			st.BG = indexed(n - 40)
		case n == 49:
			st.BG = Color{}
		case n >= 90 && n <= 97:
			st.FG = indexed(n - 90 + 8)
		case n >= 100 && n <= 107:
			st.BG = indexed(n - 100 + 8)
		}
	}
	return st
}

// sgr returns the escape sequence that sets st from a reset state.
func sgr(st Style) string {
	var b strings.Builder
	b.WriteString("\x1b[0")
	if st.Bold {
		b.WriteString(";1")
	}
	if st.Faint {
		b.WriteString(";2")
	}
	if st.Italic {
		b.WriteString(";3")
	}
	if st.Underline {
		b.WriteString(";4")
	}
	if st.Reverse {
		b.WriteString(";7")
	}
	if st.Strike {
		b.WriteString(";9")
	}
	writeColor(&b, st.FG, 30, 38)
	writeColor(&b, st.BG, 40, 48)
	b.WriteByte('m')
	return b.String()
}

func writeColor(b *strings.Builder, c Color, base, ext int) {
	switch c.Kind {
	case ColorIndexed:
		switch {
		case c.Value < 8:
			fmt.Fprintf(b, ";%d", base+int(c.Value))
		case c.Value < 16:
			fmt.Fprintf(b, ";%d", base+60+int(c.Value)-8)
		default:
			fmt.Fprintf(b, ";%d;5;%d", ext, c.Value)
		}
	case ColorRGB:
		fmt.Fprintf(b, ";%d;2;%d;%d;%d", ext, c.Value>>16&0xff, c.Value>>8&0xff, c.Value&0xff)
	}
}

// hiddenRune reports whether r changes how text shows, or does not show:
// control characters, bidi controls, and zero-width characters. The same
// list as internal/wdd (docs/split/README.md, S7).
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

// markStyle is the style of the marks of hidden characters.
var markStyle = Style{
	FG:   indexed(1),
	Bold: true,
}

// visibleRuns splits text into runs with style st. Each hidden character
// becomes a run "<U+XXXX>" with markStyle (on the background of st).
func visibleRuns(text string, st Style) []Run {
	if !strings.ContainsFunc(text, hiddenRune) {
		return []Run{
			{
				Text:  text,
				Style: st,
			},
		}
	}
	var out []Run
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, Run{
				Text:  b.String(),
				Style: st,
			})
			b.Reset()
		}
	}
	mark := markStyle
	mark.BG = st.BG
	for _, r := range text {
		if hiddenRune(r) {
			flush()
			out = append(out, Run{
				Text:  fmt.Sprintf("<U+%04X>", r),
				Style: mark,
			})
			continue
		}
		b.WriteRune(r)
	}
	flush()
	return out
}
