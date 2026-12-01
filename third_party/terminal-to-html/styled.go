package terminal

// This file is a webdiff addition (see README.webdiff.md). It gives the
// screen as lines of styled runs, so that a native client can render
// them without HTML.

import "strings"

// ColorKind tells how to read Color.Value.
type ColorKind uint8

const (
	// ColorDefault is the default color of the theme.
	ColorDefault ColorKind = iota
	// ColorIndexed is an index in the 256-color palette. 0 to 15 are
	// the theme colors.
	ColorIndexed
	// ColorRGB is 0xRRGGBB.
	ColorRGB
)

// Color is a foreground or background color.
type Color struct {
	Kind  ColorKind
	Value uint32
}

// RunStyle is the style of a run.
type RunStyle struct {
	FG, BG    Color
	Bold      bool
	Faint     bool
	Italic    bool
	Underline bool
	Strike    bool
}

// Run is text with one style and one link.
type Run struct {
	Text  string
	Style RunStyle
	// Link is the URL of an OSC 8 hyperlink, or "".
	Link string
}

// StyledLine is one line of the screen.
type StyledLine []Run

// StyledLines returns the lines of the screen as runs. A line that the
// terminal wrapped is one line, as in AsHTML. Inline images and other
// elements are left out. Spaces and tabs at the end of a line are
// removed when they have no background color.
func (s *Screen) StyledLines() []StyledLine {
	var out []StyledLine
	screen := s.screen
	for len(screen) > 0 {
		end := len(screen)
		for i, l := range screen {
			if l.newline {
				end = i + 1
				break
			}
		}
		out = append(out, styledLine(screen[:end]))
		screen = screen[end:]
	}
	return out
}

func styledLine(parts []screenLine) StyledLine {
	var line StyledLine
	var text strings.Builder
	var cur RunStyle
	var curLink string
	open := false
	flush := func() {
		if open && text.Len() > 0 {
			line = append(line, Run{
				Text:  text.String(),
				Style: cur,
				Link:  curLink,
			})
		}
		text.Reset()
	}
	for _, l := range parts {
		for x, n := range l.nodes {
			if n.style.element() {
				continue
			}
			st := n.style.runStyle()
			link := ""
			if n.style.hyperlink() {
				link = l.hyperlinks[x]
			}
			if !open || st != cur || link != curLink {
				flush()
				cur, curLink, open = st, link, true
			}
			text.WriteRune(n.blob)
		}
	}
	flush()
	// Remove the trailing blanks with no background, as AsHTML does.
	for len(line) > 0 {
		last := &line[len(line)-1]
		if last.Style.BG.Kind != ColorDefault {
			break
		}
		last.Text = strings.TrimRight(last.Text, " \t")
		if last.Text != "" {
			break
		}
		line = line[:len(line)-1]
	}
	return line
}

func (s style) runStyle() RunStyle {
	return RunStyle{
		FG:        colorOf(s.fgColorType(), s.fgColor(), 30, 90),
		BG:        colorOf(s.bgColorType(), s.bgColor(), 40, 100),
		Bold:      s.bold(),
		Faint:     s.faint(),
		Italic:    s.italic(),
		Underline: s.underline(),
		Strike:    s.strike(),
	}
}

// colorOf converts a color of a style. base and bright are the first SGR
// codes of the normal and bright colors: 30 and 90 for the foreground, 40
// and 100 for the background.
func colorOf(kind uint8, v uint32, base, bright uint32) Color {
	switch kind {
	case colorSGR:
		switch {
		case v >= base && v < base+8:
			return Color{
				Kind:  ColorIndexed,
				Value: v - base,
			}
		case v >= bright && v < bright+8:
			return Color{
				Kind:  ColorIndexed,
				Value: v - bright + 8,
			}
		}
	case color8Bit:
		return Color{
			Kind:  ColorIndexed,
			Value: v,
		}
	case color24Bit:
		return Color{
			Kind:  ColorRGB,
			Value: v,
		}
	}
	return Color{}
}
