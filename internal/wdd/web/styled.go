package web

import (
	"fmt"
	"strconv"
	"strings"

	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// styleClasses returns the CSS classes of st. They are the classes of
// terminal-to-html, which style.css and app.js know: term-fg3N and
// term-bg4N for the colors 0 to 7, term-fgi9N and term-bgi10N for 8 to
// 15, term-fgxN and term-bgxN for the other colors of the 256-color
// palette, and term-fg1 (bold), term-fg2 (faint), term-fg3 (italic),
// term-fg4 (underline), and term-fg9 (strike). app.js has a copy of
// this code for the terminal rows (styleClasses).
func styleClasses(st *hubv1.Style) []string {
	var out []string
	color := func(c *hubv1.Color, normal, bright, x string) {
		v, ok := c.GetValue().(*hubv1.Color_Indexed)
		if !ok {
			return
		}
		switch i := v.Indexed; {
		case i < 8:
			out = append(out, normal+strconv.Itoa(int(i)))
		case i < 16:
			out = append(out, bright+strconv.Itoa(int(i-8)))
		case i < 256:
			out = append(out, x+strconv.Itoa(int(i)))
		}
	}
	color(st.GetFg(), "term-fg3", "term-fgi9", "term-fgx")
	color(st.GetBg(), "term-bg4", "term-bgi10", "term-bgx")
	if st.GetBold() {
		out = append(out, "term-fg1")
	}
	if st.GetFaint() {
		out = append(out, "term-fg2")
	}
	if st.GetItalic() {
		out = append(out, "term-fg3")
	}
	if st.GetUnderline() {
		out = append(out, "term-fg4")
	}
	if st.GetStrike() {
		out = append(out, "term-fg9")
	}
	return out
}

// inlineStyle returns the CSS declarations of the 24-bit colors of st.
// The value has only fixed text and hex digits.
func inlineStyle(st *hubv1.Style) string {
	var s string
	if v, ok := st.GetFg().GetValue().(*hubv1.Color_Rgb); ok {
		s += fmt.Sprintf("color:#%06x;", v.Rgb&0xffffff)
	}
	if v, ok := st.GetBg().GetValue().(*hubv1.Color_Rgb); ok {
		s += fmt.Sprintf("background-color:#%06x;", v.Rgb&0xffffff)
	}
	return s
}

// linkHref returns the URL of a link of a run, or "". A file link goes
// to the file view of wdd. A URL link is http or https: the hub service
// drops the others, and this checks again.
func linkHref(l *hubv1.Link) string {
	switch t := l.GetTarget().(type) {
	case *hubv1.Link_File:
		f := t.File
		if f.GetRef() == nil {
			return ""
		}
		u := fileURL(f.GetRef(), f.GetPath())
		if f.GetLine() > 0 {
			u += "#L" + strconv.Itoa(int(f.GetLine()))
		}
		return u
	case *hubv1.Link_Url:
		if strings.HasPrefix(t.Url, "https://") || strings.HasPrefix(t.Url, "http://") {
			return t.Url
		}
	}
	return ""
}

// writeLine writes a whole line. A line with no text is a no-break
// space, as in terminal-to-html, so that it has the height of a line.
func writeLine(b *hb, line *hubv1.StyledLine) {
	for _, r := range line.GetRuns() {
		if r.GetText() != "" {
			writeRuns(b, line)
			return
		}
	}
	b.raw("&nbsp;")
}

// writeRuns writes the runs of a line as escaped text in spans.
func writeRuns(b *hb, line *hubv1.StyledLine) {
	for _, r := range line.GetRuns() {
		href := linkHref(r.GetLink())
		if href != "" {
			if _, ok := r.GetLink().GetTarget().(*hubv1.Link_Url); ok {
				b.f(`<a href="%s" target="_blank" rel="noopener noreferrer">`, href)
			} else {
				b.f(`<a href="%s">`, href)
			}
		}
		cls := styleClasses(r.GetStyle())
		css := inlineStyle(r.GetStyle())
		if len(cls) == 0 && css == "" {
			b.text(r.GetText())
		} else {
			b.raw(`<span`)
			if len(cls) > 0 {
				b.f(` class="%s"`, strings.Join(cls, " "))
			}
			if css != "" {
				b.f(` style="%s"`, css)
			}
			b.raw(`>`)
			b.text(r.GetText())
			b.raw(`</span>`)
		}
		if href != "" {
			b.raw(`</a>`)
		}
	}
}
