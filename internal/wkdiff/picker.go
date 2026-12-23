package wkdiff

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// This file is the fuzzy finder of the full-screen view: a query row and
// a list of matches, in place of the body of the diff. It has three
// kinds:
//
//   - g (pickFile): the files. Return goes to the file.
//   - f (pickLine): the lines of the diff. Return goes to the line.
//   - t (pickFold): the files, with their fold state. Return folds all
//     the files that match, or opens them if they are all folded.

type pickKind int

const (
	pickFile pickKind = iota
	pickLine
	pickFold
)

// pickItem is one thing that the finder can find.
type pickItem struct {
	text []rune // what the query matches, as it shows
	file int    // the index of the file in Diff.Files
	// For pickLine.
	kind byte // '+', '-', or ' '
	side string
	line int
}

type picker struct {
	kind  pickKind
	items []pickItem
	query []rune
	// The matches: indexes into items, the best first.
	hits    []int
	matches []fuzzyMatch
	sel     int // the selected match
	off     int // the first match on the screen
}

func (p *picker) title() string {
	switch p.kind {
	case pickLine:
		return "Find in diff"
	case pickFold:
		return "Fold files"
	}
	return "Go to file"
}

// newPicker makes a finder of kind over the files of the diff.
func (tv *tuiView) newPicker(kind pickKind) *picker {
	p := &picker{
		kind: kind,
	}
	for fi, f := range tv.v.diffFiles() {
		if kind != pickLine {
			p.items = append(p.items, pickItem{
				text: []rune(visibleText(f.Path)),
				file: fi,
			})
			continue
		}
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				t := strings.TrimSpace(strings.ReplaceAll(visibleText(l.Text), "\t", "  "))
				if t == "" {
					continue
				}
				it := pickItem{
					text: []rune(t),
					file: fi,
					kind: l.Kind,
					side: "new",
					line: l.New,
				}
				if l.Kind == '-' {
					it.side, it.line = "old", l.Old
				}
				p.items = append(p.items, it)
			}
		}
	}
	p.filter()
	return p
}

// filter finds the matches of the query again.
func (p *picker) filter() {
	texts := make([][]rune, len(p.items))
	for i, it := range p.items {
		texts[i] = it.text
	}
	p.hits, p.matches = fuzzyFilter(string(p.query), texts)
	p.sel, p.off = 0, 0
}

func (p *picker) move(n, listH int) {
	if len(p.hits) == 0 {
		return
	}
	p.sel = max(0, min(p.sel+n, len(p.hits)-1))
	if p.sel < p.off {
		p.off = p.sel
	}
	if p.sel >= p.off+listH {
		p.off = p.sel - listH + 1
	}
}

// pickerH is the number of rows of matches on the screen: the body less
// the query row.
func (tv *tuiView) pickerH() int {
	return max(1, tv.bodyH()-1)
}

// pickerKey handles a key in the finder.
func (tv *tuiView) pickerKey(key string) {
	p := tv.picker
	tv.dirty = true
	h := tv.pickerH()
	switch key {
	case "enter":
		tv.pickerAccept(p.sel)
	case "esc", "ctrl+c":
		tv.picker = nil
	case "backspace":
		if len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
			p.filter()
		}
	case "ctrl+u":
		p.query = nil
		p.filter()
	case "up", "ctrl+p":
		p.move(-1, h)
	case "down", "ctrl+n", "tab":
		p.move(1, h)
	case "pgup":
		p.move(-h, h)
	case "pgdown", "ctrl+d":
		p.move(h, h)
	default:
		if utf8.RuneCountInString(key) == 1 {
			p.query = append(p.query, []rune(key)...)
			p.filter()
		}
	}
}

// pickerAccept acts on the match sel, and closes the finder.
func (tv *tuiView) pickerAccept(sel int) {
	p := tv.picker
	tv.picker = nil
	tv.dirty = true
	fs := tv.v.diffFiles()
	if p.kind == pickFold {
		tv.toggleFolds(p)
		return
	}
	if sel < 0 || sel >= len(p.hits) {
		return
	}
	it := p.items[p.hits[sel]]
	if it.file >= len(fs) {
		return
	}
	switch p.kind {
	case pickFile:
		tv.goToFile(it.file)
	case pickLine:
		tv.goToLine(it.file, it.side, it.line)
	}
}

// toggleFolds folds the files that match the query of p, or opens them
// if they are all folded.
func (tv *tuiView) toggleFolds(p *picker) {
	fs := tv.v.diffFiles()
	var paths []string
	allFolded := true
	for _, i := range p.hits {
		f := p.items[i].file
		if f >= len(fs) {
			continue
		}
		paths = append(paths, fs[f].Path)
		if !tv.folded[fs[f].Path] {
			allFolded = false
		}
	}
	if len(paths) == 0 {
		return
	}
	for _, pth := range paths {
		if allFolded {
			delete(tv.folded, pth)
		} else {
			tv.folded[pth] = true
		}
	}
	tv.relayout(-1)
}

// goToFile opens the file f and puts its heading at the top.
func (tv *tuiView) goToFile(f int) {
	delete(tv.folded, tv.v.diffFiles()[f].Path)
	tv.layout()
	if f < len(tv.idx.Files) {
		tv.offset = tv.idx.Files[f].Row
	}
	tv.clamp()
}

// goToLine opens the file f and shows its line, a third of the way
// down the body.
func (tv *tuiView) goToLine(f int, side string, line int) {
	delete(tv.folded, tv.v.diffFiles()[f].Path)
	tv.layout()
	for i, m := range tv.idx.Meta {
		if m.Kind == 'l' && m.File == f && m.Side == side && m.Line == line {
			tv.offset = i - tv.bodyH()/3
			break
		}
	}
	tv.clamp()
}

// pickerRows returns the rows of the body for the finder.
func (tv *tuiView) pickerRows() []string {
	p := tv.picker
	w := tv.t.w
	h := tv.pickerH()
	bg := paneBar.BG
	q := text(" "+p.title()+" ", Style{BG: bg, Bold: true})
	q = append(q, text("› ", Style{BG: bg, FG: indexed(4), Bold: true})...)
	q = append(q, text(string(p.query), Style{BG: bg})...)
	q = append(q, text("▏", Style{BG: bg, FG: indexed(4), Bold: true})...)
	count := text(fmt.Sprintf(" %d/%d ", len(p.hits), len(p.items)), Style{BG: bg, Faint: true})
	rows := []string{emitRow(w, leftRight(w, q, count), &bg)}
	for y := range h {
		k := p.off + y
		if k >= len(p.hits) {
			if k == 0 {
				rows = append(rows, emitRow(w, text("   No matches.", faintStyle), nil))
				continue
			}
			rows = append(rows, "")
			continue
		}
		rows = append(rows, tv.pickerRow(p, k, w))
	}
	return rows
}

var (
	pickSel   = Style{BG: indexed(238)}
	pickMatch = Style{FG: indexed(3), Bold: true}
)

// pickerRow is the row of the match k.
func (tv *tuiView) pickerRow(p *picker, k, w int) string {
	it := p.items[p.hits[k]]
	m := p.matches[k]
	fs := tv.v.diffFiles()
	var base Style
	var fill *Color
	if k == p.sel {
		base = pickSel
		fill = &pickSel.BG
	}
	st := func(s Style) Style {
		if s.BG.Kind == ColorDefault {
			s.BG = base.BG
		}
		return s
	}
	marked := func(runes []rune, pos []int, s Style) []cell {
		var cs []cell
		j := 0
		for i, r := range runes {
			c := st(s)
			for j < len(pos) && pos[j] < i {
				j++
			}
			if j < len(pos) && pos[j] == i {
				c = st(pickMatch)
			}
			cs = append(cs, text(string(r), c)...)
		}
		return cs
	}
	lead := text(" ", st(Style{}))
	if k == p.sel {
		lead = text("▌", st(Style{FG: indexed(4)}))
	}
	switch p.kind {
	case pickLine:
		f := fs[it.file]
		loc := text(fmt.Sprintf(" %s:%d", path.Base(f.Path), it.line), st(Style{Faint: true}))
		sign, sst := " ", Style{Faint: true}
		switch it.kind {
		case '+':
			sign, sst = "+", Style{FG: indexed(2)}
		case '-':
			sign, sst = "-", Style{FG: indexed(1)}
		}
		left := append(lead, text(sign+" ", st(sst))...)
		left = append(left, marked(it.text, m.pos, Style{})...)
		return emitRow(w, leftRight(w, left, loc), fill)
	default:
		f := fs[it.file]
		left := append(lead, text(string(f.Status)+" ", st(statusStyle(f.Status)))...)
		if p.kind == pickFold {
			mark := "▾ "
			if tv.folded[f.Path] {
				mark = "▸ "
			}
			left = append(left, text(mark, st(Style{Faint: true}))...)
		}
		// The name is bold, as in the headings.
		dir := len([]rune(path.Dir(visibleText(f.Path)) + "/"))
		if !strings.Contains(f.Path, "/") {
			dir = 0
		}
		var name []cell
		for i, c := range marked(it.text, m.pos, Style{}) {
			if i >= dir && c.style.FG.Kind == ColorDefault {
				c.style.Bold = true
			}
			name = append(name, c)
		}
		right := append(statCells(f.Added, f.Removed, f.Binary), text(" ", st(Style{}))...)
		for i := range right {
			right[i].style = st(right[i].style)
		}
		room := w - cellsWidth(left) - cellsWidth(right) - 1
		left = append(left, truncateLeft(name, max(room, 6))...)
		return emitRow(w, leftRight(w, left, right), fill)
	}
}

// pickerTap acts on a tap at row y of the screen (1 is the query row).
func (tv *tuiView) pickerTap(y int) {
	p := tv.picker
	tv.dirty = true
	k := p.off + y - 2
	if y < 2 || k >= len(p.hits) {
		return
	}
	tv.pickerAccept(k)
}

// isTestFile reports whether a path is a test: a Go test, a test or spec
// file of JavaScript or TypeScript, a Python test, or a file in a test
// directory. The full-screen view folds them at first.
func isTestFile(p string) bool {
	base := path.Base(p)
	for _, dir := range strings.Split(path.Dir(p), "/") {
		switch dir {
		case "testdata", "test", "tests", "__tests__", "__snapshots__":
			return true
		}
	}
	name := strings.TrimSuffix(base, path.Ext(base))
	switch {
	case strings.HasSuffix(name, "_test"), strings.HasSuffix(name, ".test"), strings.HasSuffix(name, ".spec"):
		return true
	case strings.HasSuffix(base, ".py") && strings.HasPrefix(base, "test_"):
		return true
	}
	return false
}
