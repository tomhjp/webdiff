package wkdiff

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// This file is the navigator (wk nav): a full-screen view of the
// changes of the branch, for iOS. It shows the size of the whole change,
// one row for the uncommitted changes, and one row for each commit. A tap
// on one shows its files. A tap on a file shows its diff in a split (the
// file pane: wk diff -file, in the scrollback, which Rex scrolls on the
// phone). The file pane can switch to the full-screen view to comment.

// NavConfig is the config of the navigator.
type NavConfig struct {
	Dir   string
	Base  string // the base branch (default: the default branch)
	Agent string // the Rex block of the agent
	// Client is the Rex app that opened the navigator. With Remote
	// Control on in the app, the navigator asks it to show the panes
	// that it opens.
	Client string
	// Background keeps the navigator from showing itself when it
	// starts, for a pane that opens beside the pane that you use.
	Background bool
	Log        func(format string, args ...any)
}

const (
	navChanges = "changes"
	navFiles   = "files"

	filePaneLabel = "wk-file"
)

// navSel is a change that the files view shows.
type navSel struct {
	scope  Scope
	commit string
	label  string
	stat   Stat
}

type navView struct {
	cfg   NavConfig
	repo  *Repo
	store *commentStore
	rc    *rexClient // nil outside Rex
	t     *tui

	view   string
	offset int
	msg    string

	// The changes.
	branch      string
	baseName    string
	all         Stat
	uncommitted Stat
	commits     []Commit
	fingerprint string
	loadErr     error

	// The files view.
	sel   navSel
	files []*File

	// The file pane.
	pane     string // the block, or ""
	paneMode string // "read" or "comment"
	paneFile string
	// paneSet is when the navigator last set the mode or the file of the
	// pane. A state of the pane (PaneState) that is older is old.
	paneSet time.Time
	// stateSeen is the time of the last state of the pane that the
	// navigator read.
	stateSeen time.Time

	app *appRef // the app of NavConfig.Client, or nil
}

// Nav runs the navigator until the user quits.
func Nav(ctx context.Context, cfg NavConfig) error {
	if cfg.Log == nil {
		cfg.Log = func(string, ...any) {}
	}
	repo, err := OpenRepo(ctx, cfg.Dir)
	if err != nil {
		return err
	}
	nv := &navView{
		cfg:   cfg,
		repo:  repo,
		store: newCommentStore(repo),
		view:  navChanges,
	}
	nv.rc, _ = newRexClient()
	if nv.rc != nil && cfg.Client != "" {
		nv.app = nv.rc.newAppRef(ctx, cfg.Client)
	}
	nv.load(ctx)
	if len(nv.commits) == 0 {
		// No commits on the branch yet: the files of all changes.
		nv.showFiles(ctx, nv.allSel())
	}
	t, err := openTUI()
	if err != nil {
		return err
	}
	nv.t = t
	fmt.Fprint(t.out, "\x1b]2;changes "+visibleText(repo.Name)+"\x07")
	defer func() {
		t.close()
		if nv.pane != "" && nv.rc != nil {
			nv.rc.closeBlock(context.Background(), nv.pane)
		}
	}()
	nv.draw()
	if !cfg.Background {
		nv.showPane(ctx, "")
	}

	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	// The state of the pane changes when you scroll in it, so read it
	// often. It is a small file.
	stateTick := time.NewTicker(paneStateEvery)
	defer stateTick.Stop()
	type checkResult struct {
		fp       string
		paneGone bool
	}
	checked := make(chan checkResult, 1)
	checking := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-t.inputs:
			if !ok {
				return nil
			}
			if nv.handle(ctx, ev) {
				return nil
			}
		drain:
			for {
				select {
				case ev, ok := <-t.inputs:
					if !ok {
						return nil
					}
					if nv.handle(ctx, ev) {
						return nil
					}
				default:
					break drain
				}
			}
		case <-tick.C:
			if checking {
				continue
			}
			checking = true
			pane := nv.pane
			go func() {
				var r checkResult
				r.fp = nv.currentFingerprint(ctx)
				if pane != "" && nv.rc != nil {
					r.paneGone = !nv.rc.blockExists(ctx, pane)
				}
				checked <- r
			}()
			continue
		case <-stateTick.C:
			if !nv.readPaneState() {
				continue
			}
		case r := <-checked:
			checking = false
			if r.paneGone {
				nv.pane, nv.paneFile = "", ""
			}
			if r.fp != "" && r.fp != nv.fingerprint {
				nv.load(ctx)
				if nv.view == navFiles {
					nv.reloadFiles(ctx)
				}
			}
		}
		nv.draw()
	}
}

// currentFingerprint returns a string that changes when the changes
// view can change: HEAD, the merge base, and the working tree. HEAD is
// necessary because a commit changes the commits and the uncommitted
// changes, but not the merge base or the working tree. It returns "" on
// an error.
func (nv *navView) currentFingerprint(ctx context.Context) string {
	head, err := nv.repo.git(ctx, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ""
	}
	fp, err := nv.repo.Fingerprint(ctx, ScopeBranch, nv.cfg.Base)
	if err != nil {
		return ""
	}
	return head + " " + fp
}

// load reads the changes of the branch.
func (nv *navView) load(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	nv.loadErr = nil
	r := nv.repo
	nv.branch, _ = r.git(ctx, nil, "rev-parse", "--abbrev-ref", "HEAD")
	// Read HEAD before the rest. If a commit comes during the load, the
	// next check sees a different HEAD and loads again.
	head, _ := r.git(ctx, nil, "rev-parse", "--verify", "HEAD")
	rg, err := r.Resolve(ctx, ScopeBranch, nv.cfg.Base)
	if err != nil {
		nv.loadErr = err
		return
	}
	nv.baseName = strings.TrimSuffix(rg.Label, "…working tree")
	nv.all, _ = r.DiffStat(ctx, rg)
	base := rg.Base
	nv.fingerprint = head + " " + rg.Base + " " + rg.Target
	rg.Close()
	nv.uncommitted = Stat{}
	if rg, err := r.Resolve(ctx, ScopeUncommitted, ""); err == nil {
		nv.uncommitted, _ = r.DiffStat(ctx, rg)
		rg.Close()
	}
	nv.commits, err = r.Commits(ctx, base)
	if err != nil {
		nv.loadErr = err
	}
}

func (nv *navView) allSel() navSel {
	return navSel{
		scope: ScopeBranch,
		label: "All changes",
		stat:  nv.all,
	}
}

func (nv *navView) showFiles(ctx context.Context, sel navSel) {
	nv.sel = sel
	nv.view = navFiles
	nv.offset = 0
	nv.reloadFiles(ctx)
}

// reloadFiles reads the files of the change of the files view.
func (nv *navView) reloadFiles(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	nv.files = nil
	arg := nv.cfg.Base
	if nv.sel.scope == ScopeCommit {
		arg = nv.sel.commit
	}
	rg, err := nv.repo.Resolve(ctx, nv.sel.scope, arg)
	if err != nil {
		nv.msg = err.Error()
		return
	}
	defer rg.Close()
	d, err := Compute(ctx, nv.repo, rg, Options{
		NoFilter: true,
	})
	if err != nil {
		nv.msg = err.Error()
		return
	}
	nv.files = d.Files
	if nv.sel.scope != ScopeCommit {
		nv.sel.stat = Stat{
			Files:   len(d.Files),
			Added:   d.Added,
			Removed: d.Removed,
		}
	}
}

// navRow is a row of the list, and what a tap on it does.
type navRow struct {
	cells  []cell
	action string
	sel    navSel
	file   *File
	fill   *Color
}

func statText(st Stat, files bool) []cell {
	var cs []cell
	if files {
		n := fmt.Sprintf("%d files ", st.Files)
		if st.Files == 1 {
			n = "1 file "
		}
		cs = text(n, faintStyle)
	}
	return append(cs, statCells(st.Added, st.Removed, false)...)
}

// leftRight lays out left and right in a row of width w.
func leftRight(w int, left, right []cell) []cell {
	room := w - cellsWidth(right) - 1
	if room < 6 {
		return truncate(left, w)
	}
	left = truncate(left, room)
	out := append(left, pad(w-cellsWidth(left)-cellsWidth(right), Style{})...)
	return append(out, right...)
}

func (nv *navView) changeRows() []navRow {
	w := nv.t.w
	var rows []navRow
	add := func(r navRow) { rows = append(rows, r) }
	if nv.loadErr != nil {
		for _, r := range wrapCells(text(" "+nv.loadErr.Error(), Style{FG: indexed(1)}), w, w) {
			add(navRow{cells: r})
		}
		return rows
	}
	add(navRow{
		cells:  leftRight(w, text(" All changes", Style{Bold: true}), statText(nv.all, true)),
		action: "files",
		sel:    nv.allSel(),
	})
	add(navRow{
		cells:  text("   "+nv.baseName+"…working tree", faintStyle),
		action: "files",
		sel:    nv.allSel(),
	})
	add(navRow{})
	if nv.uncommitted.Files > 0 {
		sel := navSel{
			scope: ScopeUncommitted,
			label: "Uncommitted",
			stat:  nv.uncommitted,
		}
		left := text(" ● ", Style{FG: indexed(3)})
		left = append(left, text("Uncommitted", Style{Bold: true})...)
		add(navRow{
			cells:  leftRight(w, left, statText(nv.uncommitted, true)),
			action: "files",
			sel:    sel,
		})
	}
	if len(nv.commits) == 0 && nv.uncommitted.Files == 0 {
		add(navRow{cells: text(" No changes.", faintStyle)})
	}
	for _, c := range nv.commits {
		sel := navSel{
			scope:  ScopeCommit,
			commit: c.SHA,
			label:  c.Short + " " + c.Subject,
			stat:   c.Stat,
		}
		left := text(" "+c.Short+" ", Style{FG: indexed(3)})
		left = append(left, text(c.Subject, Style{})...)
		add(navRow{
			cells:  leftRight(w, left, statText(c.Stat, false)),
			action: "files",
			sel:    sel,
		})
	}
	return rows
}

func (nv *navView) fileRows() []navRow {
	w := nv.t.w
	var rows []navRow
	if nv.msg != "" {
		rows = append(rows, navRow{cells: text(" "+nv.msg, Style{FG: indexed(1)})})
	}
	if len(nv.files) == 0 && nv.msg == "" {
		rows = append(rows, navRow{cells: text(" No files changed.", faintStyle)})
	}
	for _, f := range nv.files {
		left := text(" "+string(f.Status)+" ", statusStyle(f.Status))
		left = append(left, pathCells(f)...)
		right := statCells(f.Added, f.Removed, f.Binary)
		room := w - cellsWidth(right) - 1
		left = truncateLeft(left, max(room, 6))
		cs := append(left, pad(w-cellsWidth(left)-cellsWidth(right), Style{})...)
		cs = append(cs, right...)
		var fill *Color
		if f.Path == nv.paneFile && nv.pane != "" {
			// The file that the pane shows.
			bg := indexed(237)
			for i := range cs {
				if cs[i].style.BG.Kind == ColorDefault {
					cs[i].style.BG = bg
				}
			}
			fill = &bg
		}
		rows = append(rows, navRow{
			cells:  cs,
			action: "open",
			file:   f,
			fill:   fill,
		})
	}
	return rows
}

// fixedRows returns the rows at the top that do not scroll, with their
// buttons.
func (nv *navView) fixedRows() ([]string, []button) {
	w := nv.t.w
	bg := paneBar.BG
	var rows []string
	var buttons []button

	// Row 0: the views, and send.
	rb := &rowBuilder{}
	view := map[bool]Style{true: btnActive, false: btnStyle}
	rb.add(text(" ", paneBar))
	rb.button(" Changes ", view[nv.view == navChanges], "changes", "")
	rb.add(text(" ", paneBar))
	rb.button(" Files ", view[nv.view == navFiles], "files", "")
	if n := len(nv.store.load()); n > 0 {
		rb.add(text(" ", paneBar))
		rb.button(fmt.Sprintf(" Send %d ▸ ", n), btnStyle, "send", "")
	}
	rb.add(text(" ", paneBar))
	rb.button(" ✕ ", btnDanger, "quit", "")
	rows = append(rows, emitRow(w, rb.cells, &bg))
	buttons = append(buttons, rb.buttons...)

	// Row 1: what the list shows.
	var left, right []cell
	if nv.view == navChanges {
		left = text(" "+nv.branch, Style{BG: bg, Bold: true})
		left = append(left, text(" vs "+nv.baseName, Style{BG: bg, Faint: true})...)
		right = statText(nv.all, false)
	} else {
		left = text(" "+nv.sel.label, Style{BG: bg, Bold: true})
		right = statText(nv.sel.stat, true)
	}
	for i := range right {
		right[i].style.BG = bg
	}
	rows = append(rows, emitRow(w, leftRight(w, left, right), &bg))

	// Row 2, with a file pane: the mode of the pane.
	if nv.pane != "" {
		rb := &rowBuilder{
			y: len(rows),
		}
		rb.add(text(" ", Style{}))
		rb.button(" Read ", view[nv.paneMode != "comment"], "read", "")
		rb.add(text(" ", Style{}))
		rb.button(" ✎ Comment ", view[nv.paneMode == "comment"], "comment", "")
		rb.add(text(" ", Style{}))
		rb.add(truncateLeft(text(path.Base(nv.paneFile), faintStyle), max(1, w-cellsWidth(rb.cells))))
		rows = append(rows, emitRow(w, rb.cells, nil))
		buttons = append(buttons, rb.buttons...)
	}
	return rows, buttons
}

func (nv *navView) listRows() []navRow {
	if nv.view == navFiles {
		return nv.fileRows()
	}
	return nv.changeRows()
}

func (nv *navView) draw() {
	fixed, _ := nv.fixedRows()
	list := nv.listRows()
	h := nv.t.h - len(fixed)
	nv.offset = max(0, min(nv.offset, len(list)-h))
	rows := fixed
	for i := nv.offset; i < len(list) && len(rows) < nv.t.h; i++ {
		rows = append(rows, emitRow(nv.t.w, list[i].cells, list[i].fill))
	}
	nv.t.draw(rows)
}

// handle acts on one input. It returns true to quit.
func (nv *navView) handle(ctx context.Context, ev input) bool {
	switch ev.kind {
	case inResize:
		nv.t.size()
	case inWheel:
		nv.offset += ev.dy
	case inKey:
		switch ev.key {
		case "q", "ctrl+c":
			return true
		case "j", "down":
			nv.offset++
		case "k", "up":
			nv.offset--
		case "esc", "h", "left":
			nv.view, nv.offset = navChanges, 0
		case "f":
			nv.showFiles(ctx, nv.allSel())
		case "t":
			if nv.paneMode == "comment" {
				nv.setMode(ctx, "read")
			} else {
				nv.setMode(ctx, "comment")
			}
		case "r":
			nv.load(ctx)
			if nv.view == navFiles {
				nv.reloadFiles(ctx)
			}
		}
	case inTap:
		return nv.tap(ctx, ev.x, ev.y)
	}
	return false
}

func (nv *navView) tap(ctx context.Context, x, y int) bool {
	fixed, buttons := nv.fixedRows()
	if y < len(fixed) {
		b, ok := hit(buttons, x, y)
		if !ok {
			if y == 0 {
				nv.offset = 0
			}
			return false
		}
		switch b.action {
		case "quit":
			return true
		case "changes":
			nv.view, nv.offset = navChanges, 0
		case "files":
			if nv.view != navFiles {
				nv.showFiles(ctx, nv.allSel())
			}
		case "send":
			nv.send(ctx)
		case "read":
			nv.setMode(ctx, "read")
		case "comment":
			nv.setMode(ctx, "comment")
		}
		return false
	}
	list := nv.listRows()
	i := nv.offset + y - len(fixed)
	if i < 0 || i >= len(list) {
		return false
	}
	r := list[i]
	switch r.action {
	case "files":
		nv.msg = ""
		nv.showFiles(ctx, r.sel)
	case "open":
		nv.open(ctx, r.file)
	}
	return false
}

// open shows the diff of a file in the file pane, and makes the pane if
// there is none.
func (nv *navView) open(ctx context.Context, f *File) {
	if nv.rc == nil {
		nv.msg = "Not in Rex: no pane for the file."
		return
	}
	// The pane shows the whole diff of the change, from the heading of
	// the file.
	req := Request{
		Scope:  nv.sel.scope,
		Base:   nv.cfg.Base,
		Commit: nv.sel.commit,
		Focus:  f.Path,
	}
	if nv.pane != "" && nv.rc.blockExists(ctx, nv.pane) {
		b, _ := json.Marshal(req)
		p := RequestPath(nv.pane)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			nv.msg = err.Error()
			return
		}
		if err := nv.rc.write(ctx, nv.pane, "o"); err != nil {
			nv.msg = err.Error()
			return
		}
		nv.paneFile, nv.paneSet = f.Path, time.Now()
		nv.showPane(ctx, nv.pane)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		nv.msg = err.Error()
		return
	}
	argv := []string{exe, "diff", "-scope", string(req.Scope), "-focus", req.Focus}
	if req.Commit != "" {
		argv = append(argv, "-commit", req.Commit)
	}
	if req.Base != "" {
		argv = append(argv, "-base", req.Base)
	}
	if nv.cfg.Agent != "" {
		argv = append(argv, "-agent", nv.cfg.Agent)
	}
	if nv.cfg.Client != "" {
		argv = append(argv, "-client", nv.cfg.Client)
	}
	// A narrow pane (a phone) puts the file below the list.
	down := nv.t.w < MobileBelow
	ratio := 0.4
	if down {
		ratio = 0.35
	}
	id, err := nv.rc.split(ctx, filePaneLabel, nv.repo.Top, argv, down, ratio, nv.app == nil)
	if err != nil {
		nv.msg = err.Error()
		return
	}
	nv.pane, nv.paneFile, nv.paneMode, nv.paneSet = id, f.Path, "read", time.Now()
	nv.showPane(ctx, id)
}

// readPaneState reads the state of the file pane (PaneState): its mode,
// and the file at the top of its view. It returns true if the state
// changed what the navigator shows.
func (nv *navView) readPaneState() bool {
	if nv.pane == "" {
		return false
	}
	p := PaneStatePath(nv.pane)
	fi, err := os.Stat(p)
	if err != nil || !fi.ModTime().After(nv.stateSeen) {
		return false
	}
	nv.stateSeen = fi.ModTime()
	if fi.ModTime().Before(nv.paneSet) {
		return false // older than what the navigator asked for
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	var st PaneState
	if json.Unmarshal(b, &st) != nil {
		return false
	}
	changed := false
	if st.Mode != "" && st.Mode != nv.paneMode {
		nv.paneMode, changed = st.Mode, true
	}
	if st.File != "" && st.File != nv.paneFile {
		nv.paneFile, changed = st.File, true
		nv.showListFile(st.File)
	}
	return changed
}

// showListFile scrolls the files view so that the row of the file p is
// on the screen.
func (nv *navView) showListFile(p string) {
	if nv.view != navFiles || nv.t == nil {
		return
	}
	fixed, _ := nv.fixedRows()
	h := nv.t.h - len(fixed)
	for i, r := range nv.fileRows() {
		if r.file == nil || r.file.Path != p {
			continue
		}
		if i < nv.offset {
			nv.offset = i
		} else if i >= nv.offset+h {
			nv.offset = i - h + 1
		}
		return
	}
}

// showPane shows a pane (the navigator if block is ""): with Remote
// Control, the app shows it; else it gets the focus of the session, which
// the Mac follows and the iPhone does not.
func (nv *navView) showPane(ctx context.Context, block string) {
	if nv.rc == nil {
		return
	}
	if block == "" {
		block = nv.rc.block
	}
	if nv.app == nil {
		nv.rc.focus(ctx, block)
		return
	}
	rc, app := nv.rc, nv.app
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rc.show(ctx, app, block); err != nil {
			nv.cfg.Log("show %s: %v", block, err)
		} else {
			nv.cfg.Log("show %s: done", block)
		}
	}()
}

// setMode puts the file pane in the scrollback view (read) or the
// full-screen view (comment), and focuses it. It types R or C, which ask
// for a mode, so that a stale idea of the mode cannot switch it back.
func (nv *navView) setMode(ctx context.Context, mode string) {
	if nv.pane == "" || nv.rc == nil {
		return
	}
	key := "R"
	if mode == "comment" {
		key = "C"
	}
	if err := nv.rc.write(ctx, nv.pane, key); err != nil {
		nv.msg = err.Error()
		return
	}
	nv.paneMode, nv.paneSet = mode, time.Now()
	nv.showPane(ctx, nv.pane)
}

func (nv *navView) send(ctx context.Context) {
	cs := nv.store.load()
	switch {
	case len(cs) == 0:
	case nv.rc == nil || nv.cfg.Agent == "":
		nv.msg = "No agent pane: open wk from the agent's pane."
	default:
		if err := nv.rc.paste(ctx, nv.cfg.Agent, formatReview(cs)); err != nil {
			nv.msg = err.Error()
			return
		}
		nv.store.save(nil)
		nv.rc.focus(ctx, nv.cfg.Agent)
	}
}
