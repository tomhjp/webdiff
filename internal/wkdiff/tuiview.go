package wkdiff

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// This file is the full-screen view of wk diff (-tui). Unlike the
// scrollback view, it draws and scrolls the diff itself, so it can keep a
// heading row on the screen, take taps on any row, and keep its place
// when it renders again. The cost: it scrolls by whole rows, and over
// the network each scroll step is a round trip.

// tuiView is the state of the full-screen view.
type tuiView struct {
	v *viewer
	t *tui

	rows   []string
	idx    Index
	gen    int // the generation of rows
	offset int // the first row of the diff in the body
	view   string
	cOff   int // the first row of the comment list
	msg    string

	compose *composer
	picker  *picker // the fuzzy finder, if it is open (picker.go)

	// What the screen shows now, so that a scroll only moves rows.
	drawnValid  bool
	drawnOffset int
	drawnGen    int
	drawnBodyH  int
	dirty       bool
}

// composer is the comment box at the bottom of the screen.
type composer struct {
	file       int
	path, side string
	line       int
	code       string
	buf        []rune
}

const (
	viewDiff     = "diff"
	viewComments = "comments"
)

var (
	paneBar    = Style{BG: indexed(236)}
	btnStyle   = Style{BG: indexed(238), FG: indexed(15)}
	btnActive  = Style{BG: indexed(4), FG: indexed(15), Bold: true}
	btnDanger  = Style{BG: indexed(238), FG: indexed(9)}
	faintStyle = Style{Faint: true}
)

// emitRow lays out cells as one row of width w.
func emitRow(w int, cs []cell, fill *Color) string {
	p := &page{
		width: w,
	}
	p.emit(false, truncate(cs, w), fill)
	return p.rows[0]
}

// runTUI is the full-screen view. It returns "scroll" to switch to the
// scrollback view, "restart" to start a new binary, or "" to quit.
func (v *viewer) runTUI(ctx context.Context) (string, error) {
	t := newTUI(v.in)
	tv := &tuiView{
		v:    v,
		t:    t,
		view: viewDiff,
	}
	// Turn off autowrap, so that a row that we measured too wide cannot
	// take two rows.
	fmt.Fprint(t.out, "\x1b[?7l")
	defer func() {
		fmt.Fprint(t.out, "\x1b[?7h")
		t.close()
		// The scrollback view starts at the file that this view showed.
		if f := tv.currentFile(); f >= 0 {
			v.cfg.Focus = v.diff.Files[f].Path
		}
	}()
	v.title()
	v.index.Mode = "comment"
	v.writeIndex()
	tv.layout()
	tv.focus()
	tv.frame()

	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	checked := make(chan string, 1)
	checking := false
	for {
		select {
		case <-ctx.Done():
			return "", nil
		case <-v.cfg.Restart:
			return "restart", nil
		case ev, ok := <-t.inputs:
			if !ok {
				return "", nil
			}
			if next, done := tv.handle(ctx, ev); done {
				return next, nil
			}
			// Take all inputs that are already here before the next
			// frame, so that a fast scroll costs one frame.
		drain:
			for {
				select {
				case ev, ok := <-t.inputs:
					if !ok {
						return "", nil
					}
					if next, done := tv.handle(ctx, ev); done {
						return next, nil
					}
				default:
					break drain
				}
			}
		case <-tick.C:
			if st := v.store.stamp(); st != v.commentStamp {
				v.commentStamp = st
				v.comments = v.store.load()
				tv.relayout(-1)
			}
			if !checking && !v.stale {
				checking = true
				scope := v.scope
				go func() {
					fp, _ := v.repo.Fingerprint(ctx, scope, v.scopeArg())
					checked <- string(scope) + "\x00" + fp
				}()
			}
		case res := <-checked:
			checking = false
			scope, fp, _ := strings.Cut(res, "\x00")
			if Scope(scope) == v.scope && fp != "" && fp != v.fingerprint {
				v.stale = true
				v.title()
				tv.dirty = true
			}
		}
		tv.frame()
	}
}

// layout renders the rows for the width of the screen.
func (tv *tuiView) layout() {
	v, w := tv.v, tv.t.w
	tv.gen++
	tv.dirty = true
	if v.renderErr != nil || v.diff == nil {
		msg := "no diff"
		if v.renderErr != nil {
			msg = v.renderErr.Error()
		}
		p := &page{
			width: w,
		}
		for _, row := range wrapCells(text(" "+msg, Style{FG: indexed(1)}), w, w) {
			p.emit(false, row, nil)
		}
		tv.rows, tv.idx = p.rows, Index{
			Meta: p.meta,
		}
		return
	}
	v.foldTests()
	tv.rows, tv.idx = Render(v.diff, v.meta, w, v.layoutFor(w), RenderOptions{
		Comments:  v.commentMap(),
		Folded:    v.folded,
		Collapsed: tv.allFolded(),
		NoMarks:   true,
		NoSummary: v.cfg.File != "",
		Kitty:     false, // rows are drawn in parts here: half blocks
	})
}

// relayout renders again and keeps the place: the row at screen row y of
// the body (or the first row with a meaning at or below the top, if y is
// -1) stays where it is.
func (tv *tuiView) relayout(y int) {
	if y < 0 && tv.offset == 0 {
		tv.layout() // the top stays at the top
		tv.clamp()
		return
	}
	at := tv.offset
	if y >= 0 {
		at = tv.offset + y
	} else {
		for at < len(tv.rows) && at < tv.offset+tv.bodyH() && tv.idx.Meta[at].Kind == 0 {
			at++
		}
	}
	var anchor RowMeta
	dist := 0
	if at < len(tv.idx.Meta) {
		anchor, dist = tv.idx.Meta[at], at-tv.offset
	}
	tv.layout()
	if anchor.Kind == 0 {
		tv.clamp()
		return
	}
	// The same row, or the heading of its file if the file is folded.
	best := -1
	for i, m := range tv.idx.Meta {
		if m == anchor {
			best = i
			break
		}
		if best < 0 && m.Kind == 'h' && m.File == anchor.File {
			best = i
		}
	}
	if best >= 0 {
		tv.offset = best - dist
	}
	tv.clamp()
}

// focus puts the heading of the file of Config.Focus at the top of the
// body, or the top of the diff if there is no focus. It opens the file
// if it is folded.
func (tv *tuiView) focus() {
	tv.offset = 0
	if f := tv.v.focusFile(); f >= 0 && f < len(tv.idx.Files) {
		if tv.v.folded[tv.v.diff.Files[f].Path] {
			delete(tv.v.folded, tv.v.diff.Files[f].Path)
			tv.layout()
		}
		tv.offset = tv.idx.Files[f].Row
	}
	tv.clamp()
	tv.dirty = true
}

// bodyH is the number of rows of the diff (or the list) on the screen.
func (tv *tuiView) bodyH() int {
	return max(1, tv.t.h-1-tv.composerH())
}

func (tv *tuiView) composerH() int {
	if tv.compose == nil {
		return 0
	}
	n := len(wrapCells(text(string(tv.compose.buf)+"▏", Style{}), tv.t.w-2, tv.t.w-2))
	return 2 + min(max(n, 2), 6)
}

func (tv *tuiView) clamp() {
	tv.offset = max(0, min(tv.offset, len(tv.rows)-tv.bodyH()))
}

// targets returns the rows of the file headings, and with hunks also the
// rows of the hunk headings, in order.
func (tv *tuiView) targets(hunks bool) []int {
	var out []int
	for _, f := range tv.idx.Files {
		out = append(out, f.Row)
		if hunks {
			out = append(out, f.Hunks...)
		}
	}
	slices.Sort(out)
	return out
}

func (tv *tuiView) jumpNext(hunks bool, dir int) {
	ts := tv.targets(hunks)
	if dir > 0 {
		for _, r := range ts {
			if r > tv.offset {
				tv.offset = r
				break
			}
		}
	} else {
		for i := len(ts) - 1; i >= 0; i-- {
			if ts[i] < tv.offset {
				tv.offset = ts[i]
				break
			}
		}
	}
	tv.clamp()
}

// handle changes the state for one input. done is true to leave the
// view: next is "scroll" for the scrollback view, or "" to quit.
func (tv *tuiView) handle(ctx context.Context, ev input) (next string, done bool) {
	v := tv.v
	switch ev.kind {
	case inResize:
		tv.t.size()
		tv.relayout(-1)
		return "", false
	}
	if p := tv.picker; p != nil && !(ev.kind == inTap && ev.y == 0) {
		// The finder is under the heading row.
		ev.y--
		p.input(ev)
		tv.dirty = true
		if p.done {
			tv.pickerDone()
		}
		return "", false
	}
	switch ev.kind {
	case inWheel:
		step := max(v.cfg.Wheel, 1)
		if tv.view == viewComments {
			tv.cOff += ev.dy * step
			tv.dirty = true
		} else {
			tv.offset += ev.dy * step
			tv.clamp()
		}
		return "", false
	case inPaste:
		if tv.compose != nil {
			tv.compose.buf = append(tv.compose.buf, []rune(ev.text)...)
			tv.dirty = true
		}
		return "", false
	case inTap:
		// A tap on the heading row closes the finder.
		tv.picker = nil
		if tv.tap(ctx, ev.x, ev.y) == "read" {
			return "scroll", true
		}
		return "", false
	}

	// A key.
	if tv.compose != nil {
		c := tv.compose
		tv.dirty = true
		switch ev.key {
		case "enter":
			tv.saveComment()
		case "esc", "ctrl+c":
			tv.compose = nil
			tv.clamp()
		case "backspace":
			if len(c.buf) > 0 {
				c.buf = c.buf[:len(c.buf)-1]
			}
		case "ctrl+u":
			c.buf = nil
		case "tab", "up", "down", "left", "right", "pgup", "pgdown", "delete", "ctrl+d":
		default:
			c.buf = append(c.buf, []rune(ev.key)...)
		}
		return "", false
	}
	half := tv.bodyH() / 2
	move := func(n int) {
		if tv.view == viewComments {
			tv.cOff += n
			tv.dirty = true
		} else {
			tv.offset += n
			tv.clamp()
		}
	}
	switch ev.key {
	case "q", "ctrl+c":
		return "", true
	case "T", "R":
		// T switches; R (from the navigator) asks for the scrollback
		// view (read), and C for this view (comment).
		return "scroll", true
	case "g":
		tv.openPicker(pickFile)
	case "f":
		tv.openPicker(pickLine)
	case "t":
		tv.openPicker(pickFold)
	case "o":
		ok, same := v.loadRequest()
		if !ok {
			break
		}
		v.updateApp(ctx)
		tv.compose = nil
		if !same {
			v.comments = v.store.load()
			v.recompute(ctx)
			v.title()
			tv.layout()
		}
		tv.setView(viewDiff)
		tv.focus()
	case "esc":
		if tv.view == viewComments {
			tv.setView(viewDiff)
		}
	case "j", "down":
		move(1)
	case "k", "up":
		move(-1)
	case "ctrl+d":
		move(half)
	case "ctrl+u":
		move(-half)
	case " ", "pgdown":
		move(tv.bodyH() - 1)
	case "pgup":
		move(-(tv.bodyH() - 1))
	case "home":
		tv.offset, tv.cOff = 0, 0
		tv.dirty = true
	case "G", "end":
		tv.offset = len(tv.rows)
		tv.clamp()
	case "]":
		tv.jumpNext(true, 1)
	case "[":
		tv.jumpNext(true, -1)
	case "}", "f2":
		tv.jumpNext(false, 1)
	case "{", "f1":
		tv.jumpNext(false, -1)
	case "tab":
		if tv.view == viewDiff {
			tv.setView(viewComments)
		} else {
			tv.setView(viewDiff)
		}
	case "z":
		tv.toggleFoldAll()
	case "r":
		tv.refresh(ctx)
	case "u", "b", "c":
		s, _ := ParseScope(ev.key)
		v.scope = s
		tv.offset = 0
		tv.refresh(ctx)
	case "l":
		switch v.layout {
		case "auto", "":
			v.layout = string(LayoutDesktop)
		case string(LayoutDesktop):
			v.layout = string(LayoutMobile)
		default:
			v.layout = "auto"
		}
		tv.relayout(-1)
	}
	return "", false
}

// openPicker opens the fuzzy finder of kind over the diff.
func (tv *tuiView) openPicker(kind pickKind) {
	if tv.v.diff == nil {
		return
	}
	tv.setView(viewDiff)
	tv.picker = newPicker(kind, tv.v.diffFiles(), tv.v.folded)
}

// pickerDone acts on the choice of the finder, and closes it.
func (tv *tuiView) pickerDone() {
	p := tv.picker
	tv.picker = nil
	tv.dirty = true
	if p.kind == pickFold {
		if p.ok {
			p.toggleFolds(tv.v.folded)
			tv.relayout(-1)
		}
		return
	}
	it, ok := p.choice()
	if !ok {
		return
	}
	switch p.kind {
	case pickFile:
		tv.goToFile(it.file)
	case pickLine:
		tv.goToLine(it.file, it.side, it.line)
	}
}

// goToFile opens the file f and puts its heading at the top.
func (tv *tuiView) goToFile(f int) {
	delete(tv.v.folded, tv.v.diffFiles()[f].Path)
	tv.layout()
	if f < len(tv.idx.Files) {
		tv.offset = tv.idx.Files[f].Row
	}
	tv.clamp()
}

// goToLine opens the file f and shows its line, a third of the way
// down the body.
func (tv *tuiView) goToLine(f int, side string, line int) {
	delete(tv.v.folded, tv.v.diffFiles()[f].Path)
	tv.layout()
	if i := tv.idx.lineRow(f, side, line); i >= 0 {
		tv.offset = i - tv.bodyH()/3
	}
	tv.clamp()
}

func (tv *tuiView) setView(view string) {
	tv.view = view
	tv.msg = ""
	tv.dirty = true
}

func (tv *tuiView) refresh(ctx context.Context) {
	tv.v.comments = tv.v.store.load()
	tv.v.recompute(ctx)
	tv.v.title()
	tv.relayout(-1)
}

func (tv *tuiView) toggleFoldAll() {
	allFolded := true
	for _, f := range tv.v.diffFiles() {
		if !tv.v.folded[f.Path] {
			allFolded = false
		}
	}
	tv.v.folded = map[string]bool{}
	if !allFolded {
		for _, f := range tv.v.diffFiles() {
			tv.v.folded[f.Path] = true
		}
	}
	tv.relayout(-1)
}

func (v *viewer) diffFiles() []*File {
	if v.diff == nil {
		return nil
	}
	return v.diff.Files
}

// lineCode returns the text of a line of the diff.
func (v *viewer) lineCode(file int, side string, line int) string {
	fs := v.diffFiles()
	if file < 0 || file >= len(fs) {
		return ""
	}
	for _, h := range fs[file].Hunks {
		for _, l := range h.Lines {
			if side == "old" && l.Kind == '-' && l.Old == line || side == "new" && l.Kind != '-' && l.New == line {
				return l.Text
			}
		}
	}
	return ""
}

func (tv *tuiView) saveComment() {
	c := tv.compose
	txt := strings.TrimSpace(string(c.buf))
	if txt == "" {
		return
	}
	if err := tv.v.store.add(Comment{
		Path: c.path,
		Side: c.side,
		Line: c.line,
		Code: c.code,
		Text: txt,
	}); err != nil {
		tv.msg = err.Error()
		return
	}
	tv.compose = nil
	tv.v.comments = tv.v.store.load()
	tv.v.commentStamp = tv.v.store.stamp()
	tv.v.title()
	tv.relayout(-1)
}

// The buttons of the heading row and of the comment box.
func (tv *tuiView) headingRow() *rowBuilder {
	rb := &rowBuilder{}
	view := map[bool]Style{true: btnActive, false: btnStyle}
	rb.add(text(" ", paneBar))
	rb.button(" ◂ Read ", btnStyle, "read", "")
	rb.add(text(" ", paneBar))
	rb.button(" Diff ", view[tv.view == viewDiff], "diff", "")
	rb.add(text(" ", paneBar))
	label := " Comments "
	if n := len(tv.v.comments); n > 0 {
		label = fmt.Sprintf(" Comments %d ", n)
	}
	rb.button(label, view[tv.view == viewComments], "comments", "")
	rb.add(text(" ", paneBar))
	if tv.view == viewDiff {
		if tv.allFolded() {
			rb.button(" Expand ", btnStyle, "fold", "")
		} else {
			rb.button(" Collapse ", btnStyle, "fold", "")
		}
	} else {
		rb.button(" Send to agent ▸ ", btnStyle, "send", "")
	}
	if tv.v.stale {
		rb.add(text(" ", paneBar))
		rb.button(" ↻ changed ", Style{BG: indexed(238), FG: indexed(3)}, "refresh", "")
	}
	// The place, at the right. A tap on the rest of the row goes to the
	// top.
	pos := ""
	if tv.view == viewDiff && len(tv.rows) > 0 {
		pos = fmt.Sprintf(" %d%% ", min(100, (tv.offset+tv.bodyH())*100/len(tv.rows)))
	}
	posCells := text(pos, Style{BG: paneBar.BG, Faint: true})
	if gap := tv.t.w - cellsWidth(rb.cells) - cellsWidth(posCells); gap > 0 {
		rb.add(pad(gap, paneBar))
		rb.add(posCells)
	}
	return rb
}

func (tv *tuiView) allFolded() bool {
	fs := tv.v.diffFiles()
	for _, f := range fs {
		if !tv.v.folded[f.Path] {
			return false
		}
	}
	return len(fs) > 0
}

func (tv *tuiView) composerRows() ([]string, []button) {
	c := tv.compose
	w := tv.t.w
	y0 := 1 + tv.bodyH()
	rb := &rowBuilder{
		y: y0,
	}
	rb.add(text(" ", paneBar))
	rb.button(" ✓ Save ", btnActive, "save", "")
	rb.add(text(" ", paneBar))
	rb.button(" ✕ ", btnStyle, "cancel", "")
	rb.add(text(" ", paneBar))
	loc := fmt.Sprintf("%s:%d", c.path, c.line)
	rb.add(truncateLeft(text(loc, Style{BG: paneBar.BG, Bold: true}), max(1, w-cellsWidth(rb.cells))))
	bg := paneBar.BG
	rows := []string{emitRow(w, rb.cells, &bg)}
	codeSt := Style{Faint: true}
	if c.side == "old" {
		codeSt.BG = delBG
	}
	rows = append(rows, emitRow(w, text(" "+strings.TrimSpace(c.code), codeSt), &codeSt.BG))
	body := text(string(c.buf), Style{})
	body = append(body, text("▏", Style{FG: indexed(4), Bold: true})...)
	lines := wrapCells(body, w-2, w-2)
	if n := tv.composerH() - 2; len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for _, l := range lines {
		rows = append(rows, emitRow(w, append(text(" ", Style{}), l...), nil))
	}
	for len(rows) < tv.composerH() {
		rows = append(rows, "")
	}
	return rows, rb.buttons
}

// commentListRow is a row of the comment list.
type commentListRow struct {
	row     string
	comment *Comment
	delete  [2]int // the columns of the delete button, if any
	send    bool
}

func (tv *tuiView) commentList() []commentListRow {
	w := tv.t.w
	var out []commentListRow
	add := func(cs []cell, c *Comment) {
		out = append(out, commentListRow{
			row:     emitRow(w, cs, nil),
			comment: c,
		})
	}
	if tv.msg != "" {
		add(text(" "+tv.msg, Style{FG: indexed(3)}), nil)
		add(nil, nil)
	}
	if len(tv.v.comments) == 0 {
		add(text(" No comments. Tap a line in the diff to add one.", faintStyle), nil)
	}
	for i := range tv.v.comments {
		c := &tv.v.comments[i]
		loc := fmt.Sprintf(" %s:%d", c.Path, c.Line)
		if c.Side == "old" {
			loc += " (deleted)"
		}
		del := text(" ✕ ", btnDanger)
		room := w - cellsWidth(del) - 1
		cs := truncateLeft(text(loc, Style{Bold: true}), room)
		cs = append(cs, pad(room-cellsWidth(cs), Style{})...)
		x0 := cellsWidth(cs)
		cs = append(cs, del...)
		out = append(out, commentListRow{
			row:     emitRow(w, cs, nil),
			comment: c,
			delete:  [2]int{x0, x0 + cellsWidth(del)},
		})
		codeSt := Style{Faint: true}
		if c.Side == "old" {
			codeSt.BG = delBG
		}
		add(truncate(text("   "+strings.TrimSpace(c.Code), codeSt), w), c)
		for _, r := range wrapCells(text(c.Text, Style{}), w-3, w-3) {
			add(append(text(" ▌ ", commentStyle), r...), c)
		}
		add(nil, nil)
	}
	return out
}

// tap acts on a tap at a cell of the screen. It returns "read" to switch
// to the scrollback view.
func (tv *tuiView) tap(ctx context.Context, x, y int) string {
	v := tv.v
	tv.dirty = true
	if y == 0 {
		b, ok := hit(tv.headingRow().buttons, x, 0)
		if !ok {
			tv.offset, tv.cOff = 0, 0 // a tap on the heading goes to the top
			return ""
		}
		switch b.action {
		case "read":
			return "read"
		case "diff":
			tv.setView(viewDiff)
		case "comments":
			tv.setView(viewComments)
		case "fold":
			tv.toggleFoldAll()
		case "refresh":
			tv.refresh(ctx)
		case "send":
			tv.send(ctx)
		}
		return ""
	}
	if tv.compose != nil && y > tv.bodyH() {
		_, buttons := tv.composerRows()
		if b, ok := hit(buttons, x, y); ok {
			switch b.action {
			case "save":
				tv.saveComment()
			case "cancel":
				tv.compose = nil
				tv.clamp()
			}
		}
		return ""
	}
	if tv.view == viewComments {
		list := tv.commentList()
		i := tv.cOff + y - 1
		if i < 0 || i >= len(list) || list[i].comment == nil {
			return ""
		}
		r := list[i]
		if r.delete[1] > 0 && x >= r.delete[0] && x < r.delete[1] {
			v.store.remove(r.comment.ID)
			v.comments = v.store.load()
			v.commentStamp = v.store.stamp()
			v.title()
			tv.relayout(-1)
			return ""
		}
		tv.goToComment(*r.comment)
		return ""
	}
	row := tv.offset + y - 1
	if f := tv.stickyFile(); y == 1 && f >= 0 {
		// The sticky heading folds its file, with the heading at the
		// top.
		tv.v.folded[v.diffFiles()[f].Path] = true
		tv.layout()
		tv.offset = tv.idx.Files[f].Row
		tv.clamp()
		return ""
	}
	if row < 0 || row >= len(tv.idx.Meta) {
		return ""
	}
	m := tv.idx.Meta[row]
	fs := v.diffFiles()
	switch m.Kind {
	case 'l', 'c':
		if m.File >= len(fs) {
			return ""
		}
		tv.compose = &composer{
			file: m.File,
			path: fs[m.File].Path,
			side: m.Side,
			line: m.Line,
			code: v.lineCode(m.File, m.Side, m.Line),
		}
		// Keep the line in view above the box.
		if row >= tv.offset+tv.bodyH() {
			tv.offset = row - tv.bodyH() + 1
		}
		tv.clamp()
	case 'h':
		p := fs[m.File].Path
		tv.v.folded[p] = !tv.v.folded[p]
		tv.relayout(y - 1)
	case 's':
		if m.File < len(fs) {
			delete(tv.v.folded, fs[m.File].Path)
			tv.layout()
			tv.offset = tv.idx.Files[m.File].Row
			tv.clamp()
		}
	}
	return ""
}

// goToComment shows the line of a comment in the diff.
func (tv *tuiView) goToComment(c Comment) {
	tv.setView(viewDiff)
	delete(tv.v.folded, c.Path)
	tv.layout()
	for i, m := range tv.idx.Meta {
		if m.Kind == 'l' && m.Side == c.Side && m.Line == c.Line && tv.v.diffFiles()[m.File].Path == c.Path {
			tv.offset = i - tv.bodyH()/3
			break
		}
	}
	tv.clamp()
}

func (tv *tuiView) send(ctx context.Context) {
	v := tv.v
	rc, ok := newRexClient()
	switch {
	case len(v.comments) == 0:
		tv.msg = "No comments to send."
	case !ok || v.cfg.Agent == "":
		tv.msg = "No agent pane: open the diff from the agent's pane."
	default:
		n := len(v.comments)
		if err := rc.paste(ctx, v.cfg.Agent, formatReview(v.comments)); err != nil {
			tv.msg = err.Error()
			return
		}
		v.store.save(nil)
		v.comments = nil
		v.commentStamp = v.store.stamp()
		v.title()
		tv.relayout(-1)
		tv.msg = fmt.Sprintf("Sent %d comments to the agent.", n)
		rc.focus(ctx, v.cfg.Agent)
	}
}

// frame draws the screen. When only the place in the diff changed, it
// moves the rows with a scroll region and draws only the new rows.
func (tv *tuiView) frame() {
	t := tv.t
	w := t.w
	bodyH := tv.bodyH()
	var b strings.Builder
	b.WriteString("\x1b[?2026h") // one synchronized update
	put := func(y int, row string) {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[2K%s\x1b[0m", y+1, row)
	}
	bg := paneBar.BG
	put(0, emitRow(w, tv.headingRow().cells, &bg))

	// The first row of the body is the heading of the file at the top,
	// so it is always on the screen (a sticky heading). It is not in the
	// scroll region.
	delta := tv.offset - tv.drawnOffset
	scrollOnly := tv.view == viewDiff && tv.picker == nil && !tv.dirty && tv.drawnValid &&
		tv.drawnGen == tv.gen && tv.drawnBodyH == bodyH && delta != 0 && abs(delta) < bodyH-1
	switch {
	case scrollOnly:
		// DECSTBM over the body under the sticky row, then scroll up
		// (S) or down (T), and draw only the new rows.
		fmt.Fprintf(&b, "\x1b[3;%dr", 1+bodyH)
		if delta > 0 {
			fmt.Fprintf(&b, "\x1b[%dS", delta)
		} else {
			fmt.Fprintf(&b, "\x1b[%dT", -delta)
		}
		b.WriteString("\x1b[r")
		from, to := 1, 1-delta
		if delta > 0 {
			from, to = bodyH-delta, bodyH
		}
		for y := from; y < to; y++ {
			put(1+y, tv.rowAt(tv.offset+y))
		}
		put(1, tv.topRow())
	case tv.dirty || delta != 0 || !tv.drawnValid || tv.drawnBodyH != bodyH || tv.drawnGen != tv.gen:
		if tv.picker != nil {
			for y, row := range tv.picker.rows(w, bodyH) {
				put(1+y, row)
			}
		} else if tv.view == viewComments {
			list := tv.commentList()
			tv.cOff = max(0, min(tv.cOff, len(list)-bodyH))
			for y := 0; y < bodyH; y++ {
				row := ""
				if i := tv.cOff + y; i < len(list) {
					row = list[i].row
				}
				put(1+y, row)
			}
		} else {
			put(1, tv.topRow())
			for y := 1; y < bodyH; y++ {
				put(1+y, tv.rowAt(tv.offset+y))
			}
		}
		if tv.compose != nil {
			rows, _ := tv.composerRows()
			for i, r := range rows {
				put(1+bodyH+i, r)
			}
		}
	}
	b.WriteString("\x1b[?2026l")
	fmt.Fprint(t.out, b.String())
	tv.drawnValid, tv.drawnOffset, tv.drawnGen, tv.drawnBodyH, tv.dirty = true, tv.offset, tv.gen, bodyH, false

	// Tell the navigator which file is at the top.
	st := PaneState{
		Mode: "comment",
	}
	if f := tv.currentFile(); f >= 0 {
		st.File = tv.v.diff.Files[f].Path
	}
	tv.v.writeState(st)
}

// currentFile returns the file at the top of the body, or -1: the last
// file whose heading starts at or above the top row.
func (tv *tuiView) currentFile() int {
	if tv.view != viewDiff || tv.v.diff == nil {
		return -1
	}
	f := -1
	for i, file := range tv.idx.Files {
		if file.Row <= tv.offset+1 && i < len(tv.v.diff.Files) {
			f = i
		}
	}
	return f
}

// stickyFile returns the file whose heading is above the top of the
// body, or -1.
func (tv *tuiView) stickyFile() int {
	f := -1
	for i, file := range tv.idx.Files {
		if file.TitleRow < tv.offset {
			f = i
		}
	}
	if f >= 0 && tv.offset > tv.lastRowOf(f) {
		return -1 // past the end of the file
	}
	return f
}

// lastRowOf returns the last row of the diff of file f.
func (tv *tuiView) lastRowOf(f int) int {
	if f+1 < len(tv.idx.Files) {
		return tv.idx.Files[f+1].Row - 1
	}
	return len(tv.rows) - 1
}

// topRow is the first row of the body: the sticky heading, or the row.
func (tv *tuiView) topRow() string {
	if f := tv.stickyFile(); f >= 0 {
		return tv.rowAt(tv.idx.Files[f].TitleRow)
	}
	return tv.rowAt(tv.offset)
}

func (tv *tuiView) rowAt(i int) string {
	if i < 0 || i >= len(tv.rows) {
		return ""
	}
	return tv.rows[i]
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
