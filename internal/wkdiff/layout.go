package wkdiff

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/mattn/go-runewidth"
)

// Layout is how the rows are laid out.
type Layout string

const (
	// LayoutDesktop keeps the gutter of delta.
	LayoutDesktop Layout = "desktop"
	// LayoutMobile has a compact gutter for a narrow screen.
	LayoutMobile Layout = "mobile"
)

// MobileBelow is the width under which the automatic layout is mobile.
const MobileBelow = 90

// tabWidth is the width of a tab that the pager did not change.
const tabWidth = 4

// The prompt mark (OSC 133 A). Rex jumps between these marks with
// client.prompt.next and client.prompt.previous.
const promptMark = "\x1b]133;A\x07"

var (
	barStyle = Style{
		BG: indexed(236),
	}
	// headingStyle is the background of the tall file headings.
	headingStyle = Style{
		BG: rgb(40, 52, 78),
	}
	addBG = rgb(0, 40, 0)
	delBG = rgb(63, 0, 1)
)

// Meta describes what the page shows, for its heading.
type Meta struct {
	Repo  string
	Scope Scope
	Label string
}

// Index tells which row has which file and hunk. Rows count from 0 at
// the first row that the page prints. Lua actions read it
// (docs/wk/README.md).
type Index struct {
	Generation int         `json:"generation"`
	Width      int         `json:"width"`
	Rows       int         `json:"rows"`
	Layout     Layout      `json:"layout"`
	Scope      Scope       `json:"scope"`
	Label      string      `json:"label"`
	Repo       string      `json:"repo"`
	Stale      bool        `json:"stale"`
	Collapsed  bool        `json:"collapsed"`
	Mode       string      `json:"mode"` // "read" (scrollback) or "comment" (full screen)
	Comments   int         `json:"comments"`
	Files      []IndexFile `json:"files"`
	// Meta tells what each row shows, for taps in the full-screen view.
	Meta []RowMeta `json:"-"`
}

// RowMeta tells what a row shows.
type RowMeta struct {
	Kind byte // 'l' line, 'h' file heading, 's' file in the summary, 'c' comment, 0 other
	File int  // the index of the file in Diff.Files, for l, h, s, c
	Side string
	Line int
}

// RenderOptions change what Render shows.
type RenderOptions struct {
	// Collapsed shows only the file headings.
	Collapsed bool
	// Comments shows each comment under its line. The key is
	// Comment.Key.
	Comments map[string][]Comment
	// Folded shows only the heading of these files (by path).
	Folded map[string]bool
	// NoMarks leaves out the OSC 133 marks, for the full-screen view.
	NoMarks bool
	// NoSummary leaves out the heading and the list of files, for a
	// pane of one file.
	NoSummary bool
	// Kitty draws images with kitty graphics, for a terminal with cells
	// of CellW×CellH pixels. Else images are half blocks.
	Kitty        bool
	CellW, CellH int
	// TopPad adds blank rows at the top, under a floating button bar.
	TopPad int
}

// IndexFile is one file of an Index.
type IndexFile struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Row     int    `json:"row"`
	// TitleRow is the row of the heading with the name of the file. The
	// heading starts at Row, and can have more than one row.
	TitleRow int   `json:"title_row"`
	Hunks    []int `json:"hunks"`
}

// Render lays out d for a terminal width. Each row is at most width
// cells wide, so that one row is one terminal row.
func Render(d *Diff, meta Meta, width int, layout Layout, opt RenderOptions) ([]string, Index) {
	width = max(width, 20)
	p := &page{
		width:  width,
		layout: layout,
		numW:   2,
		opt:    opt,
	}
	for _, f := range d.Files {
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				p.numW = max(p.numW, len(strconv.Itoa(max(l.Old, l.New))))
			}
		}
	}
	idx := Index{
		Width:  width,
		Layout: layout,
		Scope:  meta.Scope,
		Label:  meta.Label,
		Repo:   meta.Repo,
	}
	idx.Collapsed = opt.Collapsed
	for _, cs := range opt.Comments {
		idx.Comments += len(cs)
	}

	for range opt.TopPad {
		p.blank()
	}
	if !opt.NoSummary {
		p.summary(d, meta)
	}
	for fi, f := range d.Files {
		p.file = fi
		folded := opt.Collapsed || opt.Folded[f.Path]
		if !opt.Collapsed && (fi > 0 || !opt.NoSummary) {
			p.blank()
		}
		ifile := IndexFile{
			Path:    visibleText(f.Path),
			Status:  string(f.Status),
			Added:   f.Added,
			Removed: f.Removed,
			Row:     len(p.rows),
		}
		p.cur = RowMeta{
			Kind: 'h',
			File: fi,
		}
		ifile.TitleRow = p.fileHeading(f, folded)
		p.cur = RowMeta{}
		if folded {
			idx.Files = append(idx.Files, ifile)
			continue
		}
		for j, h := range f.Hunks {
			if j > 0 {
				ifile.Hunks = append(ifile.Hunks, len(p.rows))
			}
			p.hunkHeading(f, h, j > 0)
			for _, l := range h.Lines {
				p.line(f, l)
			}
		}
		idx.Files = append(idx.Files, ifile)
	}
	p.footer()
	idx.Rows = len(p.rows)
	idx.Meta = p.meta
	return p.rows, idx
}

type page struct {
	width  int
	layout Layout
	numW   int // the width of a line number in the mobile gutter
	opt    RenderOptions
	rows   []string
	meta   []RowMeta // one for each row
	cur    RowMeta   // the meta of the rows that emit adds now
	file   int       // the index of the file that is laid out now
	images int       // the kitty images so far, for their IDs
}

// cell is one character on the screen.
type cell struct {
	text  string
	w     int
	style Style
}

func (p *page) blank() {
	p.rows = append(p.rows, "")
	p.meta = append(p.meta, p.cur)
}

// emit adds a row from cells. fill, if set, paints the rest of the row.
func (p *page) emit(mark bool, cells []cell, fill *Color) {
	var b strings.Builder
	if mark && !p.opt.NoMarks {
		b.WriteString(promptMark)
	}
	w := 0
	var cur Style
	started := false
	for _, c := range cells {
		if !started || c.style != cur {
			b.WriteString(sgr(c.style))
			cur, started = c.style, true
		}
		b.WriteString(c.text)
		w += c.w
	}
	if fill != nil && w < p.width {
		// Erase to the end of the row with the fill background. Not
		// when the row is full: then the cursor waits to wrap, and
		// some terminals erase the last cell.
		b.WriteString(sgr(Style{
			BG: *fill,
		}))
		b.WriteString("\x1b[K")
		started = true
	}
	if started {
		b.WriteString("\x1b[0m")
	}
	p.rows = append(p.rows, b.String())
	p.meta = append(p.meta, p.cur)
}

// cellsOf makes cells from runs. col is the column of the first cell,
// for tab stops. Zero-width characters join the cell before them.
func cellsOf(runs []Run, col int) []cell {
	var out []cell
	for _, r := range runs {
		for _, ch := range r.Text {
			if ch == '\t' {
				n := tabWidth - col%tabWidth
				for range n {
					out = append(out, cell{
						text:  " ",
						w:     1,
						style: r.Style,
					})
				}
				col += n
				continue
			}
			w := runewidth.RuneWidth(ch)
			if w == 0 && len(out) > 0 {
				out[len(out)-1].text += string(ch)
				continue
			}
			if w == 0 {
				continue
			}
			out = append(out, cell{
				text:  string(ch),
				w:     w,
				style: r.Style,
			})
			col += w
		}
	}
	return out
}

func cellsWidth(cs []cell) int {
	w := 0
	for _, c := range cs {
		w += c.w
	}
	return w
}

// wrapCells cuts cells into rows: the first of at most w cells, the
// others of at most rest cells. It cuts after a space in the second half
// of a row if there is one.
func wrapCells(cs []cell, w, rest int) [][]cell {
	w, rest = max(w, 1), max(rest, 1)
	var rows [][]cell
	for len(cs) > 0 {
		if len(rows) == 1 {
			w = rest
		}
		used, n := 0, 0
		for n < len(cs) && used+cs[n].w <= w {
			used += cs[n].w
			n++
		}
		if n == len(cs) {
			rows = append(rows, cs)
			break
		}
		if n == 0 {
			n = 1 // a wide character in a column that is too narrow
		}
		cut := n
		for i := n - 1; i > n/2; i-- {
			if cs[i].text == " " {
				cut = i + 1
				break
			}
		}
		rows = append(rows, cs[:cut])
		cs = cs[cut:]
	}
	if len(rows) == 0 {
		rows = append(rows, nil)
	}
	return rows
}

// truncate shortens cells to at most w cells, with "…" at the end.
func truncate(cs []cell, w int) []cell {
	if cellsWidth(cs) <= w {
		return cs
	}
	var out []cell
	used := 0
	for _, c := range cs {
		if used+c.w > w-1 {
			break
		}
		out = append(out, c)
		used += c.w
	}
	st := Style{}
	if len(out) > 0 {
		st = out[len(out)-1].style
	}
	return append(out, cell{
		text:  "…",
		w:     1,
		style: st,
	})
}

// truncateLeft shortens cells to at most w cells, with "…" at the start.
func truncateLeft(cs []cell, w int) []cell {
	if cellsWidth(cs) <= w {
		return cs
	}
	used := 0
	i := len(cs)
	for i > 0 && used+cs[i-1].w <= w-1 {
		i--
		used += cs[i].w
	}
	st := Style{}
	if i < len(cs) {
		st = cs[i].style
	}
	return append([]cell{
		{
			text:  "…",
			w:     1,
			style: st,
		},
	}, cs[i:]...)
}

func text(s string, st Style) []cell {
	return cellsOf(visibleRuns(s, st), 0)
}

func pad(n int, st Style) []cell {
	out := make([]cell, 0, max(n, 0))
	for range n {
		out = append(out, cell{
			text:  " ",
			w:     1,
			style: st,
		})
	}
	return out
}

// bar lays out left and right in one row with the bar background. The
// left part shortens first, at its start if leftCut is true.
func (p *page) bar(mark bool, left, right []cell, leftCut bool) {
	p.barIn(barStyle, mark, left, right, leftCut)
}

// barIn is bar with the background of st.
func (p *page) barIn(st Style, mark bool, left, right []cell, leftCut bool) {
	onBar := func(cs []cell) []cell {
		out := make([]cell, len(cs))
		for i, c := range cs {
			c.style.BG = st.BG
			out[i] = c
		}
		return out
	}
	left, right = onBar(left), onBar(right)
	room := p.width - cellsWidth(right) - 1
	if room < 8 {
		right = nil
		room = p.width
	}
	if leftCut {
		left = truncateLeft(left, room)
	} else {
		left = truncate(left, room)
	}
	row := append(left, pad(p.width-cellsWidth(left)-cellsWidth(right), st)...)
	row = append(row, right...)
	p.emit(mark, row, nil)
}

func statCells(added, removed int, binary bool) []cell {
	if binary {
		return text("binary ", Style{Faint: true})
	}
	var cs []cell
	if added > 0 {
		cs = append(cs, text(fmt.Sprintf("+%d", added), Style{FG: indexed(2)})...)
	}
	if removed > 0 {
		if len(cs) > 0 {
			cs = append(cs, text(" ", Style{})...)
		}
		cs = append(cs, text(fmt.Sprintf("−%d", removed), Style{FG: indexed(1)})...)
	}
	return append(cs, text(" ", Style{})...)
}

func statusStyle(s byte) Style {
	switch s {
	case 'A':
		return Style{FG: indexed(2), Bold: true}
	case 'D':
		return Style{FG: indexed(1), Bold: true}
	case 'R', 'C':
		return Style{FG: indexed(6), Bold: true}
	}
	return Style{FG: indexed(3), Bold: true}
}

// pathCells shows a path with its directory faint and its name bold.
func pathCells(f *File) []cell {
	var cs []cell
	if f.OldPath != "" {
		cs = append(cs, text(f.OldPath+" → ", Style{Faint: true})...)
	}
	dir, name := path.Split(f.Path)
	cs = append(cs, text(dir, Style{})...)
	return append(cs, text(name, Style{Bold: true})...)
}

func (p *page) summary(d *Diff, meta Meta) {
	left := text(" "+meta.Repo, Style{Bold: true})
	scope := text("  "+string(meta.Scope)+": "+meta.Label, Style{})
	files := fmt.Sprintf("%d files ", len(d.Files))
	if len(d.Files) == 1 {
		files = "1 file "
	}
	right := text(files, Style{Faint: true})
	right = append(right, statCells(d.Added, d.Removed, false)...)
	if cellsWidth(left)+cellsWidth(scope)+cellsWidth(right)+1 <= p.width {
		p.bar(true, append(left, scope...), right, false)
	} else {
		// Narrow: the scope gets its own row.
		p.bar(true, left, right, false)
		p.bar(false, scope, nil, false)
	}
	if len(d.Files) == 0 {
		p.blank()
		p.emit(false, text("  No changes.", Style{Faint: true}), nil)
		return
	}
	if p.opt.Collapsed {
		return // the headings are the list
	}
	for fi, f := range d.Files {
		p.cur = RowMeta{
			Kind: 's',
			File: fi,
		}
		left := text(" "+string(f.Status)+" ", statusStyle(f.Status))
		left = append(left, pathCells(f)...)
		right := statCells(f.Added, f.Removed, f.Binary)
		room := p.width - cellsWidth(right) - 1
		left = truncateLeft(left, room)
		row := append(left, pad(p.width-cellsWidth(left)-cellsWidth(right), Style{})...)
		p.emit(false, append(row, right...), nil)
	}
	p.cur = RowMeta{}
}

// fileHeading adds the heading of a file, and returns the row with its
// name. The heading is tall, so that it is easy to see: a half-row edge,
// the name of the file, its directory (and its old name), and a half-row
// edge. A folded file has the same heading, with "folded", and nothing
// under it.
func (p *page) fileHeading(f *File, folded bool) int {
	right := statCells(f.Added, f.Removed, f.Binary)
	if n := p.fileComments(f); n > 0 {
		right = append(text(fmt.Sprintf("● %d  ", n), commentStyle), right...)
	}
	if folded {
		right = append(text("folded  ", Style{FG: indexed(250), Faint: true}), right...)
	}
	status := text(" "+string(f.Status)+" ", statusStyle(f.Status))
	edge := Style{
		FG: headingStyle.BG,
	}
	p.emit(true, text(strings.Repeat("▄", p.width), edge), nil)
	title := len(p.rows)
	dir, name := path.Split(f.Path)
	if f.Path == CommitMessagePath {
		dir, name = "", f.Path
	}
	p.barIn(headingStyle, false, append(status, text(name, Style{Bold: true, FG: indexed(15)})...), right, false)
	sub := Style{FG: indexed(250)}
	if dir != "" {
		p.barIn(headingStyle, false, append(text("   ", sub), text(strings.TrimSuffix(dir, "/"), sub)...), nil, true)
	}
	if f.OldPath != "" {
		p.barIn(headingStyle, false, append(text("   ← ", sub), text(f.OldPath, sub)...), nil, true)
	}
	p.emit(false, text(strings.Repeat("▀", p.width), edge), nil)
	if folded {
		return title
	}
	for _, m := range f.Meta {
		p.emit(false, truncate(text("  "+m, Style{Faint: true}), p.width), nil)
	}
	if f.Binary && len(f.Images) > 0 {
		for i := range f.Images {
			im := &f.Images[i]
			p.emit(false, truncate(text(imageCaption(*im), Style{Faint: true}), p.width), nil)
			switch {
			case im.Img == nil:
			case p.opt.Kitty:
				cols, rows := kittySize(im.Img, p.width-2, p.opt.CellW, p.opt.CellH)
				p.images++
				esc := cell{
					text: kittyImage(p.images, im.kittyData(), cols, rows),
				}
				p.emit(false, []cell{{text: " ", w: 1}, esc}, nil)
				for range rows - 1 {
					p.blank()
				}
				p.blank()
			default:
				for _, row := range imageRows(im.Img, p.width-2) {
					p.emit(false, append(text(" ", Style{}), row...), nil)
				}
			}
		}
	} else if f.Binary {
		p.emit(false, text("  binary file", Style{Faint: true}), nil)
	} else if len(f.Hunks) == 0 && len(f.Meta) == 0 {
		msg := "  no content change"
		switch f.Status {
		case 'A':
			msg = "  empty file"
		case 'D':
			msg = "  empty file deleted"
		}
		p.emit(false, text(msg, Style{Faint: true}), nil)
	}
	return title
}

var commentStyle = Style{
	FG: indexed(3),
}

func (p *page) fileComments(f *File) int {
	n := 0
	for _, cs := range p.opt.Comments {
		if len(cs) > 0 && cs[0].Path == f.Path {
			n += len(cs)
		}
	}
	return n
}

// hunkHeading adds the heading of a hunk, with the name of the file at
// the right, so that a screen in a long file shows which file it is.
func (p *page) hunkHeading(f *File, h *Hunk, mark bool) {
	frag := Style{FG: indexed(6), Faint: true}
	rng := "@@ " + h.Range + " @@"
	if p.layout == LayoutMobile {
		rng = fmt.Sprintf("@@ %d", h.NewStart)
	}
	left := text(rng, frag)
	if h.Context != "" {
		left = append(left, text(" "+h.Context, Style{Faint: true})...)
	}
	right := text(path.Base(f.Path)+" ", Style{FG: indexed(4)})
	// The name keeps at least the room of the range, and the context
	// shortens first.
	right = truncateLeft(right, max(p.width-cellsWidth(text(rng, frag))-2, 6))
	room := p.width - cellsWidth(right) - 1
	if room < 4 {
		p.emit(mark, truncate(left, p.width), nil)
		return
	}
	left = truncate(left, room)
	row := append(left, pad(p.width-cellsWidth(left)-cellsWidth(right), Style{})...)
	p.emit(mark, append(row, right...), nil)
}

// The styles of the gutter that wk makes, as delta's defaults.
var (
	numStyleCtx = Style{FG: rgb(68, 68, 68)}
	numStyleAdd = Style{FG: indexed(28)}
	numStyleDel = Style{FG: indexed(88)}
	sepStyle    = Style{FG: indexed(4)}
)

func (p *page) line(f *File, l Line) {
	// The code and its background.
	var code []Run
	var fill *Color
	if l.Code != nil {
		code = l.Code
		if l.HasFill {
			c := l.Fill
			fill = &c
		}
	} else {
		st := Style{}
		switch l.Kind {
		case '+':
			st.BG = addBG
		case '-':
			st.BG = delBG
		}
		code = visibleRuns(l.Text, st)
		if l.Kind != ' ' {
			c := st.BG
			fill = &c
		}
	}

	// The gutter of the first row and of the continuation rows.
	var first, cont []cell
	switch {
	case p.layout == LayoutMobile:
		n, st := l.New, numStyleCtx
		switch l.Kind {
		case '+':
			st = numStyleAdd
			st.FG = indexed(2)
		case '-':
			n, st = l.Old, numStyleDel
			st.FG = indexed(1)
		}
		first = text(fmt.Sprintf("%*d ", p.numW, n), st)
		cont = pad(p.numW+1, Style{})
	case l.Gutter != nil:
		first = cellsOf(l.Gutter, 0)
		cont = pad(cellsWidth(first), Style{})
		if n := len(first); n > 0 && first[n-1].text == "│" {
			cont[len(cont)-1] = first[n-1]
		}
	default:
		// No delta gutter: numbers as delta shows them, and the
		// prefix of git.
		oldS, newS := "", ""
		ost, nst := numStyleCtx, numStyleCtx
		if l.Old > 0 {
			oldS = strconv.Itoa(l.Old)
		}
		if l.New > 0 {
			newS = strconv.Itoa(l.New)
		}
		switch l.Kind {
		case '+':
			nst = numStyleAdd
		case '-':
			ost = numStyleDel
		}
		first = text(fmt.Sprintf("%*s ", p.numW+1, oldS), ost)
		first = append(first, text("⋮", sepStyle)...)
		first = append(first, text(fmt.Sprintf("%*s ", p.numW+1, newS), nst)...)
		first = append(first, text("│", sepStyle)...)
		cont = pad(cellsWidth(first)-1, Style{})
		cont = append(cont, text("│", sepStyle)...)
	}
	gw := cellsWidth(first)
	if gw > p.width/2 {
		first, cont = nil, nil
		gw = 0
	}
	side, n := "new", l.New
	if l.Kind == '-' {
		side, n = "old", l.Old
	}
	comments := p.opt.Comments[lineKey(f.Path, side, n)]
	p.cur = RowMeta{
		Kind: 'l',
		File: p.file,
		Side: side,
		Line: n,
	}
	defer func() { p.cur = RowMeta{} }()
	if len(comments) > 0 {
		first = append([]cell{}, first...)
		for i := range first {
			if len(comments) > 0 && strings.TrimSpace(first[i].text) != "" && first[i].text != "│" && first[i].text != "⋮" {
				first[i].style.FG = indexed(3)
				first[i].style.Bold = true
			}
		}
	}
	cs := cellsOf(code, 0)
	cw := p.width - gw
	// A continuation row starts under the code of the first row, two
	// cells in (as an editor's break indent), but at most a third of
	// the width in.
	lead := 0
	for lead < len(cs) && cs[lead].text == " " {
		lead++
	}
	indent := min(lead+2, cw/3)
	var indentStyle Style
	if fill != nil {
		indentStyle.BG = *fill
	} else if len(cs) > 0 {
		indentStyle.BG = cs[0].style.BG
	}
	for i, row := range wrapCells(cs, cw, cw-indent) {
		var out []cell
		if i == 0 {
			out = append(out, first...)
		} else {
			out = append(append(out, cont...), pad(indent, indentStyle)...)
		}
		p.emit(false, append(out, row...), fill)
	}
	p.cur.Kind = 'c'
	for _, c := range comments {
		p.comment(gw, c)
	}
}

// comment shows a comment under its line, in the code column.
func (p *page) comment(gw int, c Comment) {
	st := Style{
		FG: indexed(3),
		BG: rgb(48, 42, 0),
	}
	bg := st.BG
	body := text(c.Text, Style{
		BG: bg,
	})
	cw := p.width - gw - 2
	if cw < 10 {
		gw, cw = 0, p.width-2
	}
	for _, row := range wrapCells(body, cw, cw) {
		out := pad(gw, Style{})
		out = append(out, text("▌ ", st)...)
		p.emit(false, append(out, row...), &bg)
	}
}

func (p *page) footer() {
	p.blank()
	p.emit(false, truncate(text(" end · r render · u/b/c scope · l layout · q quit", Style{Faint: true}), p.width), nil)
}
