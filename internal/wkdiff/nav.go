package wkdiff

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"
)

// This file is the navigator (wk nav): a full-screen view of the
// changes of the branch, for iOS. The heading has the branch and the size
// of all its changes. The list has the uncommitted changes and each
// commit, and under each one its files, with their sizes. A tap on a
// change shows or hides its files. A tap on a file shows the diff of its
// change in a split, from that file (the file pane: wk diff -focus, in
// the scrollback, which Rex scrolls on the phone). The file pane can
// switch to the full-screen view to comment.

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
	// Restart gets a value when the navigator must start again with a
	// new binary (restart.go). Nav then returns a *RestartError.
	Restart <-chan os.Signal
	// Restore is the state from the process before a restart (JSON of
	// navRestore), or "".
	Restore string
	Log     func(format string, args ...any)
}

const filePaneLabel = "wk-file"

// uncommittedKey is the key of the uncommitted changes in the maps of
// navView. The key of a commit is its SHA.
const uncommittedKey = "uncommitted"

// navExpandFirst is the number of changes (the newest) that show their
// files when the navigator first sees them.
const navExpandFirst = 3

// navChange is a change of the list: the uncommitted changes, or a
// commit.
type navChange struct {
	key    string
	scope  Scope
	commit string // for the commit scope
	stat   Stat
	// For a commit.
	short, subject, when string
}

type navView struct {
	cfg   NavConfig
	repo  *Repo
	store *commentStore
	rc    *rexClient // nil outside Rex
	t     *tui

	offset int
	msg    string

	// The changes.
	branch      string
	all         Stat
	uncommitted Stat
	commits     []Commit
	fingerprint string
	loadErr     error

	// The files of each change, by key. The files of a commit do not
	// change, so they stay. The navigator reads the uncommitted files
	// again at each load.
	files    map[string][]*File
	filesErr map[string]error
	// expanded tells which changes show their files. seen has the
	// changes that got their default.
	expanded map[string]bool
	seen     map[string]bool

	// The file pane.
	pane     string // the block, or ""
	paneMode string // "read" or "comment"
	paneKey  string // the change that the pane shows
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
	nv := newNavView(cfg, repo)
	nv.restore(cfg.Restore)
	nv.rc, _ = newRexClient()
	if nv.rc != nil && cfg.Client != "" {
		nv.app = nv.rc.newAppRef(ctx, cfg.Client)
	}
	nv.load(ctx)
	t, err := openTUI()
	if err != nil {
		return err
	}
	nv.t = t
	fmt.Fprint(t.out, "\x1b]2;changes "+visibleText(repo.Name)+"\x07")
	restarting := false
	defer func() {
		t.close()
		// After a restart, the new process uses the file pane.
		if nv.pane != "" && nv.rc != nil && !restarting {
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
		case <-cfg.Restart:
			restarting = true
			cfg.Log("restart (%s)", RestartMarker)
			return &RestartError{
				Flags: nv.restartFlags(ctx),
			}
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
				nv.pane, nv.paneKey, nv.paneFile = "", "", ""
			}
			if r.fp != "" && r.fp != nv.fingerprint {
				nv.load(ctx)
			}
		}
		nv.draw()
	}
}

func newNavView(cfg NavConfig, repo *Repo) *navView {
	return &navView{
		cfg:      cfg,
		repo:     repo,
		store:    newCommentStore(repo),
		files:    map[string][]*File{},
		filesErr: map[string]error{},
		expanded: map[string]bool{},
		seen:     map[string]bool{},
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
	delete(nv.files, uncommittedKey)
	delete(nv.filesErr, uncommittedKey)
	for i, c := range nv.changes() {
		if !nv.seen[c.key] {
			nv.seen[c.key] = true
			nv.expanded[c.key] = i < navExpandFirst
		}
		if nv.expanded[c.key] {
			nv.loadFiles(ctx, c)
		}
	}
}

// changes returns the changes of the list: the uncommitted changes (if
// there are some), then the commits, the newest first.
func (nv *navView) changes() []navChange {
	var out []navChange
	if nv.uncommitted.Files > 0 {
		out = append(out, navChange{
			key:   uncommittedKey,
			scope: ScopeUncommitted,
			stat:  nv.uncommitted,
		})
	}
	for _, c := range nv.commits {
		out = append(out, navChange{
			key:     c.SHA,
			scope:   ScopeCommit,
			commit:  c.SHA,
			stat:    c.Stat,
			short:   c.Short,
			subject: c.Subject,
			when:    c.When,
		})
	}
	return out
}

// loadFiles reads the files of c, if the navigator does not have them.
func (nv *navView) loadFiles(ctx context.Context, c navChange) {
	if _, ok := nv.files[c.key]; ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rg, err := nv.repo.Resolve(ctx, c.scope, c.commit)
	if err == nil {
		var files []*File
		files, err = ListFiles(ctx, nv.repo, rg)
		rg.Close()
		if err == nil {
			nv.files[c.key] = files
			delete(nv.filesErr, c.key)
			return
		}
	}
	nv.filesErr[c.key] = err
}

// toggle shows or hides the files of c.
func (nv *navView) toggle(ctx context.Context, c navChange) {
	nv.expanded[c.key] = !nv.expanded[c.key]
	if nv.expanded[c.key] {
		delete(nv.filesErr, c.key)
		nv.loadFiles(ctx, c)
	}
}

// navRow is a row of the list, and what a tap on it does.
type navRow struct {
	cells  []cell
	action string // "toggle" or "open"
	change navChange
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

// listRows returns the rows of the list. Each change has a heading (for
// a commit: its full subject, on more than one row if it is long, and a
// row with its short SHA, its age, and its size), then its files if it
// is expanded. A tap on the heading shows or hides the files.
func (nv *navView) listRows() []navRow {
	w := nv.t.w
	var rows []navRow
	add := func(r navRow) { rows = append(rows, r) }
	if nv.msg != "" {
		for _, r := range wrapCells(text(" "+nv.msg, Style{FG: indexed(1)}), w, w) {
			add(navRow{cells: r})
		}
	}
	if nv.loadErr != nil {
		for _, r := range wrapCells(text(" "+nv.loadErr.Error(), Style{FG: indexed(1)}), w, w) {
			add(navRow{cells: r})
		}
		return rows
	}
	changes := nv.changes()
	if len(changes) == 0 {
		add(navRow{cells: text(" No changes.", faintStyle)})
	}
	for i, c := range changes {
		if i > 0 {
			add(navRow{})
		}
		open := nv.expanded[c.key]
		arrow := text(" ▸ ", faintStyle)
		if open {
			arrow = text(" ▾ ", faintStyle)
		}
		heading := func(cs []cell) {
			add(navRow{
				cells:  cs,
				action: "toggle",
				change: c,
			})
		}
		if c.scope == ScopeUncommitted {
			left := append(arrow, text("● ", Style{FG: indexed(3)})...)
			left = append(left, text("Uncommitted", Style{Bold: true})...)
			heading(leftRight(w, left, statText(c.stat, true)))
		} else {
			for j, r := range wrapCells(text(c.subject, Style{Bold: true}), w-3, w-3) {
				lead := arrow
				if j > 0 {
					lead = pad(3, Style{})
				}
				heading(append(lead, r...))
			}
			left := text("   "+c.short, Style{FG: indexed(3)})
			left = append(left, text(" · "+c.when, faintStyle)...)
			heading(leftRight(w, left, statText(c.stat, false)))
		}
		if !open {
			continue
		}
		if err := nv.filesErr[c.key]; err != nil {
			for _, r := range wrapCells(text(err.Error(), Style{FG: indexed(1)}), w-3, w-3) {
				add(navRow{cells: append(pad(3, Style{}), r...)})
			}
			continue
		}
		files := nv.files[c.key]
		if len(files) == 0 {
			add(navRow{cells: text("   No files changed.", faintStyle)})
		}
		for _, f := range files {
			add(nv.fileRow(c, f))
		}
	}
	return rows
}

// fileRow is the row of the file f of the change c.
func (nv *navView) fileRow(c navChange, f *File) navRow {
	w := nv.t.w
	// The status stays, and the path gets shorter at its start.
	left := text("   "+string(f.Status)+" ", statusStyle(f.Status))
	right := statCells(f.Added, f.Removed, f.Binary)
	room := w - cellsWidth(left) - cellsWidth(right) - 1
	left = append(left, truncateLeft(pathCells(f), max(room, 6))...)
	cs := append(left, pad(w-cellsWidth(left)-cellsWidth(right), Style{})...)
	cs = append(cs, right...)
	var fill *Color
	if nv.pane != "" && c.key == nv.paneKey && f.Path == nv.paneFile {
		// The file that the pane shows.
		bg := indexed(237)
		for i := range cs {
			if cs[i].style.BG.Kind == ColorDefault {
				cs[i].style.BG = bg
			}
		}
		fill = &bg
	}
	return navRow{
		cells:  cs,
		action: "open",
		change: c,
		file:   f,
		fill:   fill,
	}
}

// fixedRows returns the rows at the top that do not scroll, with their
// buttons.
func (nv *navView) fixedRows() ([]string, []button) {
	w := nv.t.w
	bg := paneBar.BG
	var rows []string
	var buttons []button

	view := map[bool]Style{true: btnActive, false: btnStyle}

	// Row 0: the branch, the size of all its changes, send, and close.
	// The branch gets shorter first, then the size goes.
	right := &rowBuilder{}
	if n := len(nv.store.load()); n > 0 {
		right.add(text(" ", paneBar))
		right.button(fmt.Sprintf(" Send %d ▸ ", n), btnStyle, "send", "")
	}
	right.add(text(" ", paneBar))
	right.button(" ✕ ", btnDanger, "quit", "")
	stat := statText(nv.all, true)
	for i := range stat {
		stat[i].style.BG = bg
	}
	room := w - cellsWidth(right.cells) - 1
	if cellsWidth(stat)+12 > room {
		stat = nil
	}
	left := truncate(text(" "+nv.branch, Style{BG: bg, Bold: true}), max(room-cellsWidth(stat), 1))
	row := append(left, pad(max(room-cellsWidth(left)-cellsWidth(stat), 0), Style{BG: bg})...)
	row = append(row, stat...)
	x0 := cellsWidth(row)
	for _, b := range right.buttons {
		b.x0 += x0
		b.x1 += x0
		buttons = append(buttons, b)
	}
	rows = append(rows, emitRow(w, append(row, right.cells...), &bg))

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
		case "t":
			if nv.paneMode == "comment" {
				nv.setMode(ctx, "read")
			} else {
				nv.setMode(ctx, "comment")
			}
		case "r":
			nv.msg = ""
			nv.load(ctx)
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
	case "toggle":
		nv.msg = ""
		nv.toggle(ctx, r.change)
	case "open":
		nv.msg = ""
		nv.open(ctx, r.change, r.file)
	}
	return false
}

// open shows the diff of the change c in the file pane, from the file
// f, and makes the pane if there is none.
func (nv *navView) open(ctx context.Context, c navChange, f *File) {
	if nv.rc == nil {
		nv.msg = "Not in Rex: no pane for the file."
		return
	}
	// The pane shows the whole diff of the change, from the heading of
	// the file.
	req := Request{
		Scope:  c.scope,
		Base:   nv.cfg.Base,
		Commit: c.commit,
		Focus:  f.Path,
		// The client ID of the app changes when it connects again, so
		// the pane gets the ID of now, not cfg.Client. With an ID that
		// is gone, the pane cannot find the app, and cannot scroll.
		Client: nv.rc.currentID(ctx, nv.app),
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
		nv.paneKey, nv.paneFile, nv.paneSet = c.key, f.Path, time.Now()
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
	if req.Client != "" {
		argv = append(argv, "-client", req.Client)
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
	nv.pane, nv.paneKey, nv.paneFile, nv.paneMode, nv.paneSet = id, c.key, f.Path, "read", time.Now()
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

// showListFile scrolls the list so that the row of the file p of the
// change of the pane is on the screen.
func (nv *navView) showListFile(p string) {
	if nv.t == nil {
		return
	}
	fixed, _ := nv.fixedRows()
	h := nv.t.h - len(fixed)
	for i, r := range nv.listRows() {
		if r.file == nil || r.change.key != nv.paneKey || r.file.Path != p {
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
