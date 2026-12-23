package wkdiff

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"
)

// This file is the fuzzy finder of wk diff: a query row and a list of
// matches, as in fzf. It has three kinds:
//
//   - g (pickFile): the files. Return goes to the file.
//   - f (pickLine): the lines of the diff. Return goes to the line.
//   - t (pickFold): the files, with their fold state. Return folds all
//     the files that match, or opens them if they are all folded.
//
// The full-screen view shows the finder in place of its body. The
// scrollback view shows it on the alternate screen (runPicker), and then
// renders again or asks the app to scroll.

type pickKind int

const (
	pickFile pickKind = iota
	pickLine
	pickFold
)

// pickItem is one thing that the finder can find.
type pickItem struct {
	text []rune // what the query matches, as it shows
	file int    // the index of the file in the diff
	// For pickLine.
	kind byte // '+', '-', or ' '
	side string
	line int
}

type picker struct {
	kind   pickKind
	files  []*File
	folded map[string]bool // to show the fold state; the picker does not change it
	items  []pickItem
	query  []rune
	// The matches: indexes into items, the best first.
	hits    []int
	matches []fuzzyMatch
	sel     int // the selected match
	off     int // the first match on the screen
	h       int // the number of rows of matches on the screen

	// done is true when the user closed the finder; ok is true if it
	// was with return (or a tap on a match), and chosen is then the
	// match.
	done, ok bool
	chosen   int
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

// newPicker makes a finder of kind over files.
func newPicker(kind pickKind, files []*File, folded map[string]bool) *picker {
	p := &picker{
		kind:   kind,
		files:  files,
		folded: folded,
		h:      1,
	}
	for fi, f := range files {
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

func (p *picker) move(n int) {
	if len(p.hits) == 0 {
		return
	}
	p.sel = max(0, min(p.sel+n, len(p.hits)-1))
	if p.sel < p.off {
		p.off = p.sel
	}
	if p.sel >= p.off+p.h {
		p.off = p.sel - p.h + 1
	}
}

// input handles one input. Rows count from the query row (0).
func (p *picker) input(ev input) {
	switch ev.kind {
	case inWheel:
		p.move(ev.dy)
	case inPaste:
		p.query = append(p.query, []rune(strings.ReplaceAll(ev.text, "\n", " "))...)
		p.filter()
	case inTap:
		if k := p.off + ev.y - 1; ev.y >= 1 && k < len(p.hits) {
			p.done, p.ok, p.chosen = true, true, k
		}
	case inKey:
		p.key(ev.key)
	}
}

func (p *picker) key(key string) {
	switch key {
	case "enter":
		p.done, p.ok, p.chosen = true, true, p.sel
	case "esc", "ctrl+c":
		p.done = true
	case "backspace":
		if len(p.query) > 0 {
			p.query = p.query[:len(p.query)-1]
			p.filter()
		}
	case "ctrl+u":
		p.query = nil
		p.filter()
	case "up", "ctrl+p":
		p.move(-1)
	case "down", "ctrl+n", "tab":
		p.move(1)
	case "pgup":
		p.move(-p.h)
	case "pgdown", "ctrl+d":
		p.move(p.h)
	default:
		if utf8.RuneCountInString(key) == 1 {
			p.query = append(p.query, []rune(key)...)
			p.filter()
		}
	}
}

// choice returns the chosen item, for pickFile and pickLine.
func (p *picker) choice() (pickItem, bool) {
	if !p.ok || p.chosen < 0 || p.chosen >= len(p.hits) {
		return pickItem{}, false
	}
	it := p.items[p.hits[p.chosen]]
	return it, it.file < len(p.files)
}

// toggleFolds folds the files that match, or opens them if they are all
// folded. It returns the files that it opened.
func (p *picker) toggleFolds(folded map[string]bool) (opened []int) {
	var files []int
	allFolded := true
	for _, i := range p.hits {
		f := p.items[i].file
		if f >= len(p.files) {
			continue
		}
		files = append(files, f)
		if !folded[p.files[f].Path] {
			allFolded = false
		}
	}
	for _, f := range files {
		if allFolded {
			delete(folded, p.files[f].Path)
		} else {
			folded[p.files[f].Path] = true
		}
	}
	if allFolded {
		return files
	}
	return nil
}

// rows returns h rows of width w: the query row, then the matches.
func (p *picker) rows(w, h int) []string {
	p.h = max(1, h-1)
	bg := paneBar.BG
	q := text(" "+p.title()+" ", Style{BG: bg, Bold: true})
	q = append(q, text("› ", Style{BG: bg, FG: indexed(4), Bold: true})...)
	q = append(q, text(string(p.query), Style{BG: bg})...)
	q = append(q, text("▏", Style{BG: bg, FG: indexed(4), Bold: true})...)
	count := text(fmt.Sprintf(" %d/%d ", len(p.hits), len(p.items)), Style{BG: bg, Faint: true})
	rows := []string{emitRow(w, leftRight(w, q, count), &bg)}
	for y := range p.h {
		k := p.off + y
		switch {
		case k < len(p.hits):
			rows = append(rows, p.row(k, w))
		case k == 0:
			rows = append(rows, emitRow(w, text("   No matches.", faintStyle), nil))
		default:
			rows = append(rows, "")
		}
	}
	return rows
}

var (
	pickSel   = Style{BG: indexed(238)}
	pickMatch = Style{FG: indexed(3), Bold: true}
)

// row is the row of the match k.
func (p *picker) row(k, w int) string {
	it := p.items[p.hits[k]]
	m := p.matches[k]
	f := p.files[it.file]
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
	if p.kind == pickLine {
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
	}
	left := append(lead, text(string(f.Status)+" ", st(statusStyle(f.Status)))...)
	if p.kind == pickFold {
		mark := "▾ "
		if p.folded[f.Path] {
			mark = "▸ "
		}
		left = append(left, text(mark, st(Style{Faint: true}))...)
	}
	// The name is bold, as in the headings.
	dir := 0
	if strings.Contains(f.Path, "/") {
		dir = len([]rune(path.Dir(visibleText(f.Path)) + "/"))
	}
	var name []cell
	for i, c := range marked(it.text, m.pos, Style{}) {
		if i >= dir && c.style.FG.Kind == ColorDefault {
			c.style.Bold = true
		}
		name = append(name, c)
	}
	right := append(statCells(f.Added, f.Removed, f.Binary), text(" ", Style{})...)
	for i := range right {
		right[i].style = st(right[i].style)
	}
	room := w - cellsWidth(left) - cellsWidth(right) - 1
	left = append(left, truncateLeft(name, max(room, 6))...)
	return emitRow(w, leftRight(w, left, right), fill)
}

// runPicker shows the finder p on the alternate screen, until the user
// closes it. pending are the bytes that came after the key that opened
// it. It returns false if ctx ended or stdin closed.
func (v *viewer) runPicker(ctx context.Context, p *picker, pending []byte) bool {
	t := newTUI(v.in)
	defer func() {
		t.close()
		// The scrollback view hides the cursor; close shows it.
		io.WriteString(v.out, "\x1b[?25l")
	}()
	evs, _ := parseInput(pending)
	for _, ev := range evs {
		if p.done {
			break
		}
		p.input(ev)
	}
	for !p.done {
		t.draw(p.rows(t.w, t.h))
		select {
		case <-ctx.Done():
			return false
		case ev, ok := <-t.inputs:
			if !ok {
				return false
			}
			if ev.kind == inResize {
				t.size()
				continue
			}
			p.input(ev)
		}
	}
	return true
}

// isTestFile reports whether a path is a test: a Go test, a test or spec
// file of JavaScript or TypeScript, a Python test, or a file in a test
// directory. wk diff folds them at first.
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

// foldTests folds the test files of the diff that have no fold state
// yet. A file that the user opened stays open.
func (v *viewer) foldTests() {
	if v.folded == nil {
		v.folded = map[string]bool{}
	}
	if v.foldSeen == nil {
		v.foldSeen = map[string]bool{}
	}
	for _, f := range v.diffFiles() {
		if !v.foldSeen[f.Path] {
			v.foldSeen[f.Path] = true
			if isTestFile(f.Path) {
				v.folded[f.Path] = true
			}
		}
	}
}
