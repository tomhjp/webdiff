package wkdiff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Config is the config of the viewer.
type Config struct {
	Dir      string
	Scope    Scope
	Base     string
	Layout   string // "auto", "desktop", or "mobile"
	NoFilter bool
	// Print renders one time to stdout, and exits. It is the mode when
	// stdout is not a terminal.
	Print bool
	Width int // for Print; 0 means $COLUMNS or 100
	Log   *log.Logger

	// Agent is the Rex block of the agent that the comments go to.
	Agent string
	// TopPad is the number of blank rows at the top, under a floating
	// button bar.
	TopPad int
	// TUI uses the full-screen view (tuiview.go) and not the
	// scrollback.
	TUI bool
	// Wheel is the number of rows for one wheel step in the full-screen
	// view.
	Wheel int
	// Commit is the commit of the commit scope (default HEAD).
	Commit string
	// File limits the diff to one file. OldFile is its old name, for a
	// rename.
	File, OldFile string
	// Focus is the file that the view shows first. The full-screen view
	// starts at its heading. The scrollback view asks the app to scroll
	// to it (Remote Control).
	Focus string
	// Client is the Rex app that opened the view. With Remote Control
	// on in the app, the scrollback view asks it to scroll to the top
	// (or to Focus) after each render.
	Client string
	// Restart gets a value when the view must start again with a new
	// binary (restart.go). View then returns a *RestartError.
	Restart <-chan os.Signal
}

// Request is what the navigator asks a file pane to show
// (RequestPath). The pane reads it when it gets the key 'o'.
type Request struct {
	Scope   Scope  `json:"scope"`
	Base    string `json:"base,omitempty"`
	Commit  string `json:"commit,omitempty"`
	File    string `json:"file,omitempty"`
	OldFile string `json:"old_file,omitempty"`
	// Focus is the file to show first, in the whole diff.
	Focus string `json:"focus,omitempty"`
	// Client is the client ID of the app now (Config.Client). It
	// changes when the app connects again.
	Client string `json:"client,omitempty"`
}

// PaneState is what a file pane tells the navigator (PaneStatePath):
// its mode, and the file at the top of its view, if it knows it. The
// full-screen view knows it. The scrollback view knows only the file
// that it scrolled to: the app scrolls it, and does not tell.
type PaneState struct {
	Mode string `json:"mode"` // "read" or "comment"
	File string `json:"file,omitempty"`
}

const (
	paneStateEvery = 300 * time.Millisecond
	watchEvery     = 2 * time.Second
	resizeSettle   = 120 * time.Millisecond
)

// viewer is the state of an interactive viewer.
type viewer struct {
	cfg    Config
	repo   *Repo
	out    io.Writer
	fd     int
	scope  Scope
	layout string

	diff        *Diff
	meta        Meta
	fingerprint string
	renderErr   error
	generation  int
	stale       bool
	index       Index
	collapsed   bool
	// folded has the files that show only their heading, by path. Both
	// views use it. foldSeen has the files that got their first fold
	// state: a test file is folded at first (foldTests).
	folded   map[string]bool
	foldSeen map[string]bool
	// openFocus opens the file of Config.Focus at the next render: the
	// navigator asked for it, so it is not folded.
	openFocus bool

	store        *commentStore
	comments     []Comment
	commentStamp string

	in <-chan []byte // stdin, for both modes

	cellW, cellH int // the pixels of a cell, from the terminal size

	rex   *rexClient // nil outside Rex
	app   *appRef    // the app of Config.Client, or nil
	state PaneState  // the last state that the view wrote
	// scrollGen counts the scrolls that the view asked the app for, so
	// that an old scroll stops when a new one starts.
	scrollGen atomic.Int64
}

// scopeArg is the argument of Resolve for the scope.
func (v *viewer) scopeArg() string {
	if v.scope == ScopeCommit {
		return v.cfg.Commit
	}
	return v.cfg.Base
}

// paths is the path filter of the diff.
func (v *viewer) paths() []string {
	if v.cfg.File == "" {
		return nil
	}
	if v.cfg.OldFile != "" && v.cfg.OldFile != v.cfg.File {
		return []string{v.cfg.OldFile, v.cfg.File}
	}
	return []string{v.cfg.File}
}

// loadRequest applies the request of the navigator, if there is one. ok
// is false if there is no request. same is true if the request is for
// the diff that the view has, and only the focus changed.
func (v *viewer) loadRequest() (ok, same bool) {
	b, err := os.ReadFile(RequestPath(os.Getenv("REX_BLOCK")))
	if err != nil {
		return false, false
	}
	var r Request
	if json.Unmarshal(b, &r) != nil || (r.File == "" && r.Focus == "") {
		return false, false
	}
	same = r.Scope == v.scope && r.Base == v.cfg.Base && r.Commit == v.cfg.Commit &&
		r.File == v.cfg.File && r.OldFile == v.cfg.OldFile &&
		v.diff != nil && v.renderErr == nil && !v.stale
	v.scope = r.Scope
	v.cfg.Base, v.cfg.Commit, v.cfg.File, v.cfg.OldFile = r.Base, r.Commit, r.File, r.OldFile
	v.cfg.Focus = r.Focus
	v.openFocus = r.Focus != ""
	if r.Client != "" {
		v.cfg.Client = r.Client
	}
	return true, same
}

// focusFile returns the index in the diff of the file of Config.Focus,
// or -1.
func (v *viewer) focusFile() int {
	if v.cfg.Focus == "" || v.diff == nil {
		return -1
	}
	for i, f := range v.diff.Files {
		if f.Path == v.cfg.Focus {
			return i
		}
	}
	return -1
}

// commentMap returns the comments by line.
func (v *viewer) commentMap() map[string][]Comment {
	m := map[string][]Comment{}
	for _, c := range v.comments {
		m[c.Key()] = append(m[c.Key()], c)
	}
	return m
}

func (v *viewer) renderOptions() RenderOptions {
	return RenderOptions{
		Collapsed: v.collapsed,
		Folded:    v.folded,
		Comments:  v.commentMap(),
		TopPad:    v.cfg.TopPad,
		NoSummary: v.cfg.File != "",
		Kitty:     true,
		CellW:     v.cellW,
		CellH:     v.cellH,
	}
}

// View runs the viewer until the user quits or ctx ends.
func View(ctx context.Context, cfg Config) error {
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	repo, err := OpenRepo(ctx, cfg.Dir)
	if err != nil {
		return err
	}
	v := &viewer{
		cfg:    cfg,
		repo:   repo,
		out:    os.Stdout,
		fd:     int(os.Stdout.Fd()),
		scope:  cfg.Scope,
		layout: cfg.Layout,
		store:  newCommentStore(repo),
		folded: map[string]bool{},
		// The file that the navigator asks for is not folded.
		openFocus: cfg.Focus != "",
	}
	v.comments = v.store.load()
	v.commentStamp = v.store.stamp()
	if cfg.Print || !term.IsTerminal(v.fd) || !term.IsTerminal(int(os.Stdin.Fd())) {
		return v.printOnce(ctx)
	}
	return v.run(ctx)
}

// run switches between the scrollback view and the full-screen view
// (the key t, or the Read button), until the user quits.
func (v *viewer) run(ctx context.Context) error {
	inFd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(inFd)
	if err != nil {
		return err
	}
	defer func() {
		term.Restore(inFd, old)
		os.Remove(IndexPath(os.Getenv("REX_BLOCK")))
		os.Remove(PaneStatePath(os.Getenv("REX_BLOCK")))
	}()
	v.in = stdinBytes()
	if rc, ok := newRexClient(); ok {
		v.rex = rc
		if v.cfg.Client != "" {
			v.app = rc.newAppRef(ctx, v.cfg.Client)
		}
	}
	v.recompute(ctx)
	tui := v.cfg.TUI
	for {
		var next string
		var err error
		if tui {
			next, err = v.runTUI(ctx)
		} else {
			next, err = v.interactive(ctx)
		}
		if err != nil || next == "" {
			return err
		}
		if next == "restart" {
			v.cfg.Log.Printf("restart (%s)", RestartMarker)
			return &RestartError{
				Flags: v.restartFlags(ctx, tui),
			}
		}
		tui = next == "tui"
	}
}

func (v *viewer) printOnce(ctx context.Context) error {
	if err := v.compute(ctx); err != nil {
		return err
	}
	w := v.cfg.Width
	if w == 0 {
		fmt.Sscan(os.Getenv("COLUMNS"), &w)
	}
	if w == 0 {
		w = 100
	}
	rows, _ := Render(v.diff, v.meta, w, v.layoutFor(w), v.renderOptions())
	_, err := io.WriteString(v.out, strings.Join(rows, "\n")+"\n")
	return err
}

func (v *viewer) layoutFor(width int) Layout {
	switch v.layout {
	case string(LayoutDesktop):
		return LayoutDesktop
	case string(LayoutMobile):
		return LayoutMobile
	}
	if width < MobileBelow {
		return LayoutMobile
	}
	return LayoutDesktop
}

// compute makes the diff of the current scope.
func (v *viewer) compute(ctx context.Context) error {
	start := time.Now()
	rg, err := v.repo.Resolve(ctx, v.scope, v.scopeArg())
	if err != nil {
		return err
	}
	defer rg.Close()
	d, err := Compute(ctx, v.repo, rg, Options{
		NoFilter: v.cfg.NoFilter,
		Paths:    v.paths(),
		Images:   v.cfg.File != "" || v.cfg.Focus != "",
	})
	if err != nil {
		return err
	}
	v.diff = d
	v.meta = Meta{
		Repo:  v.repo.Name,
		Scope: v.scope,
		Label: rg.Label,
	}
	v.fingerprint = rg.Base + " " + rg.Target
	if v.scope == ScopeCommit {
		v.fingerprint = rg.Target
	}
	v.stale = false
	v.cfg.Log.Printf("compute %s: %d files, +%d -%d, %d plain, filter %q, %v", v.scope, len(d.Files), d.Added, d.Removed, d.Plain, d.Filter, time.Since(start))
	return nil
}

// interactive is the scrollback view. It returns "tui" to switch to the
// full-screen view, "restart" to start a new binary, or "" to quit.
func (v *viewer) interactive(ctx context.Context) (string, error) {
	// Hide the cursor, and turn off autowrap so that a row that is too
	// wide (a width that we measured wrong) cannot take two rows.
	io.WriteString(v.out, "\x1b[?25l\x1b[?7l")
	defer io.WriteString(v.out, "\x1b[0m\x1b[?7h\x1b[?25h")

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	v.draw()

	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	commentTick := time.NewTicker(time.Second)
	defer commentTick.Stop()
	var settle <-chan time.Time
	checking := false
	checked := make(chan string, 1)
	for {
		select {
		case <-ctx.Done():
			return "", nil
		case <-v.cfg.Restart:
			return "restart", nil
		case b, ok := <-v.in:
			if !ok {
				return "", nil
			}
			switch v.key(ctx, b) {
			case "quit":
				io.WriteString(v.out, "\r\n")
				return "", nil
			case "tui":
				return "tui", nil
			case "eof":
				return "", nil
			}
		case <-commentTick.C:
			// A new comment does not render again, so that the view
			// keeps its place. The count shows in the title.
			if st := v.store.stamp(); st != v.commentStamp {
				v.commentStamp = st
				v.comments = v.store.load()
				v.index.Comments = len(v.comments)
				v.title()
				v.writeIndex()
			}
		case <-winch:
			settle = time.After(resizeSettle)
		case <-settle:
			settle = nil
			v.draw()
		case <-tick.C:
			if checking || v.stale {
				continue
			}
			checking = true
			scope := v.scope
			go func() {
				fp, err := v.repo.Fingerprint(ctx, scope, v.scopeArg())
				if err != nil {
					fp = ""
				}
				checked <- string(scope) + "\x00" + fp
			}()
		case res := <-checked:
			checking = false
			scope, fp, _ := strings.Cut(res, "\x00")
			if Scope(scope) == v.scope && fp != "" && fp != v.fingerprint && !v.stale {
				v.stale = true
				v.title()
				v.index.Stale = true
				v.writeIndex()
			}
		}
	}
}

// key handles the keys that the Rex mode does not take. It returns
// "quit", "tui" (switch to the full-screen view), "" or "eof" (stdin
// closed).
func (v *viewer) key(ctx context.Context, b []byte) string {
	evs, _ := parseInput(b)
	for i, ev := range evs {
		if ev.kind != inKey {
			continue
		}
		switch k := ev.key; k {
		case "q", "ctrl+c":
			return "quit"
		case "T", "C":
			// T switches; C (from the navigator) asks for the
			// full-screen view (comment), and R for this view (read).
			return "tui"
		case "g", "f", "t":
			// The fuzzy finders (picker.go), with the keys that came
			// after.
			kind := map[string]pickKind{"g": pickFile, "f": pickLine, "t": pickFold}[k]
			if !v.pick(ctx, kind, evs[i+1:]) {
				return "eof"
			}
			return ""
		case "f1":
			v.jumpFile(-1)
		case "f2":
			v.jumpFile(1)
		case "o":
			ok, same := v.loadRequest()
			if ok {
				v.updateApp(ctx)
			}
			switch {
			case !ok:
			case same && !v.folded[v.cfg.Focus]:
				// The same diff: only scroll to the file.
				v.scrollToFocus()
			case same:
				v.draw() // open the file
			default:
				v.comments = v.store.load()
				v.recompute(ctx)
				v.draw()
			}
		case "r":
			v.comments = v.store.load()
			v.recompute(ctx)
			v.draw()
		case "u", "b", "c":
			s, _ := ParseScope(k)
			v.scope = s
			v.recompute(ctx)
			v.draw()
		case "z":
			v.collapsed = !v.collapsed
			v.comments = v.store.load()
			v.draw()
		case "l":
			switch v.layout {
			case "auto", "":
				v.layout = string(LayoutDesktop)
			case string(LayoutDesktop):
				v.layout = string(LayoutMobile)
			default:
				v.layout = "auto"
			}
			v.draw()
		}
	}
	return ""
}

func (v *viewer) recompute(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v.renderErr = v.compute(ctx)
	if v.renderErr != nil {
		v.cfg.Log.Printf("compute: %v", v.renderErr)
	}
}

// draw clears the screen and the scrollback, and prints all rows.
func (v *viewer) draw() {
	w, _, err := term.GetSize(v.fd)
	if err != nil || w <= 0 {
		w = 80
	}
	if ws, err := unix.IoctlGetWinsize(v.fd, unix.TIOCGWINSZ); err == nil && ws.Col > 0 && ws.Row > 0 && ws.Xpixel > 0 {
		v.cellW, v.cellH = int(ws.Xpixel)/int(ws.Col), int(ws.Ypixel)/int(ws.Row)
	}
	start := time.Now()
	var rows []string
	var idx Index
	if v.renderErr != nil || v.diff == nil {
		msg := "no diff"
		if v.renderErr != nil {
			msg = v.renderErr.Error()
		}
		p := &page{
			width: w,
		}
		for i, row := range wrapCells(text(" wk diff: "+msg, Style{FG: indexed(1)}), w, w-1) {
			if i > 0 {
				row = append(text(" ", Style{}), row...)
			}
			p.emit(i == 0, row, nil)
		}
		p.footer()
		rows = p.rows
		idx = Index{
			Width: w,
			Rows:  len(rows),
		}
	} else {
		v.foldTests()
		if v.openFocus {
			delete(v.folded, v.cfg.Focus)
			v.openFocus = false
		}
		rows, idx = Render(v.diff, v.meta, w, v.layoutFor(w), v.renderOptions())
	}
	v.generation++
	idx.Generation = v.generation
	idx.Stale = v.stale
	idx.Mode = "read"
	v.index = idx

	var b strings.Builder
	// Delete the images of the last render, then clear the screen and
	// the scrollback.
	b.WriteString(kittyDeleteAll)
	b.WriteString("\x1b[0m\x1b[H\x1b[2J\x1b[3J")
	b.WriteString(strings.Join(rows, "\r\n"))
	io.WriteString(v.out, b.String())
	v.title()
	v.writeIndex()
	v.scrollToFocus()
	v.cfg.Log.Printf("draw: %d rows, width %d, %d bytes, %v", len(rows), w, b.Len(), time.Since(start))
}

// scrollToFocus asks the app to show the heading of the file of
// Config.Focus, or the top of the rows if there is no focus (Remote
// Control).
func (v *viewer) scrollToFocus() {
	v.writeState(PaneState{
		Mode: "read",
		File: v.cfg.Focus,
	})
	if v.app == nil {
		return
	}
	row := 0
	if f := v.focusFile(); f >= 0 && f < len(v.index.Files) {
		row = v.index.Files[f].Row
	}
	v.scrollTo(row)
}

// jumpFile shows the next file (dir 1) or the previous file (dir -1),
// from the file that the view showed last (Config.Focus): the view
// cannot know where the user scrolled to. Before the first file is the
// top.
func (v *viewer) jumpFile(dir int) {
	n := min(len(v.diffFiles()), len(v.index.Files))
	if n == 0 {
		return
	}
	f := max(-1, min(v.focusFile()+dir, n-1))
	row := 0
	v.cfg.Focus = ""
	if f >= 0 {
		v.cfg.Focus, row = v.diff.Files[f].Path, v.index.Files[f].Row
	}
	v.writeState(PaneState{
		Mode: "read",
		File: v.cfg.Focus,
	})
	v.scrollFromBottom(row)
}

// scrollFromBottom asks the app to show the row at the top of the
// screen, with one scroll up from the bottom (Remote Control). A key
// press puts the app at the bottom, so after a key this needs one round
// trip, not the two of scrollTo, and the view is at the bottom for a
// shorter time.
func (v *viewer) scrollFromBottom(row int) {
	if v.app == nil {
		return
	}
	_, h, err := term.GetSize(v.fd)
	if err != nil || h <= 0 {
		v.scrollTo(row)
		return
	}
	// The top row of the screen at the bottom of the scrollback.
	bottomTop := max(0, v.index.Rows-h)
	count := row - bottomTop
	gen := v.scrollGen.Add(1)
	rc, app, rows := v.rex, v.app, v.index.Rows
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		if count != 0 && v.scrollGen.Load() == gen {
			err = rc.perform(ctx, app, "client.scroll.lines", map[string]any{
				"count": count,
			}, rc.block)
		}
		v.cfg.Log.Printf("scroll from the bottom to row %d (%d rows, height %d): %v", row, rows, h, err)
	}()
}

// scrollTo asks the app to show the row at the top of the screen
// (Remote Control). It tries for some seconds, in the background.
func (v *viewer) scrollTo(row int) {
	if v.app == nil {
		return
	}
	gen := v.scrollGen.Add(1)
	rc, app := v.rex, v.app
	go func() {
		// The app does it only for a pane that it shows ("isn't
		// available here right now"), and the navigator can show this
		// pane a moment after the render. So try for a few seconds.
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var err error
		for range 12 {
			time.Sleep(300 * time.Millisecond)
			if v.scrollGen.Load() != gen {
				return // a newer scroll replaces this one
			}
			if err = rc.perform(ctx, app, "client.scroll.top", nil, rc.block); err != nil {
				continue
			}
			if row > 0 {
				err = rc.perform(ctx, app, "client.scroll.lines", map[string]any{
					"count": row,
				}, rc.block)
			}
			v.cfg.Log.Printf("scroll to row %d: %v", row, err)
			return
		}
		v.cfg.Log.Printf("scroll to row %d: %v", row, err)
	}()
}

// pick shows a fuzzy finder of kind on the alternate screen, and acts
// on the choice: it renders again if the folds change, and asks the app
// to scroll to the file or the line (Remote Control). It returns false
// if stdin closed.
func (v *viewer) pick(ctx context.Context, kind pickKind, pending []input) bool {
	if v.diff == nil {
		return true
	}
	v.foldTests()
	p := newPicker(kind, v.diff.Files, v.folded)
	if !v.runPicker(ctx, p, pending) {
		return false
	}
	if !p.ok {
		return true
	}
	if kind == pickFold {
		if opened := p.toggleFolds(v.folded); len(opened) > 0 {
			// Show the first file that opened.
			v.cfg.Focus = v.diff.Files[opened[0]].Path
		}
		v.draw()
		return true
	}
	it, ok := p.choice()
	if !ok {
		return true
	}
	path := v.diff.Files[it.file].Path
	v.cfg.Focus = path
	switch {
	case v.folded[path]:
		delete(v.folded, path)
		v.draw() // it scrolls to the focus
	case kind == pickFile:
		v.scrollToFocus()
	}
	if kind == pickFile {
		return true
	}
	if row := v.index.lineRow(it.file, it.side, it.line); row >= 0 {
		// The line a third of the way down the screen.
		_, h, err := term.GetSize(v.fd)
		if err != nil || h <= 0 {
			h = 24
		}
		v.scrollTo(max(0, row-h/3))
	}
	return true
}

// lineRow returns the row of a line of file f, or -1.
func (idx *Index) lineRow(f int, side string, line int) int {
	for i, m := range idx.Meta {
		if m.Kind == 'l' && m.File == f && m.Side == side && m.Line == line {
			return i
		}
	}
	return -1
}

// updateApp gets the app of Config.Client again if the navigator gave a
// different client ID. If the pane got an ID that was gone when it
// started, it does not know the app, and cannot find it again without a
// new ID.
func (v *viewer) updateApp(ctx context.Context) {
	if v.rex == nil || v.cfg.Client == "" {
		return
	}
	if v.app != nil {
		v.app.mu.Lock()
		same := v.app.id == v.cfg.Client && v.app.known
		v.app.mu.Unlock()
		if same {
			return
		}
	}
	v.app = v.rex.newAppRef(ctx, v.cfg.Client)
}

// writeState writes the state of the pane for the navigator, if it
// changed.
func (v *viewer) writeState(st PaneState) {
	if st == v.state {
		return
	}
	v.state = st
	p := PaneStatePath(os.Getenv("REX_BLOCK"))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	b, _ := json.Marshal(st)
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, p)
	}
}

// title sets the title of the terminal, which Rex shows on the tab.
func (v *viewer) title() {
	t := "diff " + v.repo.Name + " " + string(v.scope)
	if v.cfg.File != "" {
		t = "diff " + path.Base(v.cfg.File)
	}
	if n := len(v.comments); n == 1 {
		t += " · 1 comment"
	} else if n > 1 {
		t += fmt.Sprintf(" · %d comments", n)
	}
	if v.stale {
		t += " (changed: r)"
	}
	fmt.Fprintf(v.out, "\x1b]2;%s\x07", visibleText(t))
}

func (v *viewer) writeIndex() {
	p := IndexPath(os.Getenv("REX_BLOCK"))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		v.cfg.Log.Printf("index: %v", err)
		return
	}
	b, _ := json.Marshal(v.index)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		v.cfg.Log.Printf("index: %v", err)
		return
	}
	os.Rename(tmp, p)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// RequestPath returns the file of the request of the navigator to the
// file pane in block.
func RequestPath(block string) string {
	return filepath.Join(filepath.Dir(IndexPath(block)), "req-"+filepath.Base(IndexPath(block)))
}

// PaneStatePath returns the file of the state of the pane in block
// (PaneState).
func PaneStatePath(block string) string {
	return filepath.Join(filepath.Dir(IndexPath(block)), "state-"+filepath.Base(IndexPath(block)))
}

// IndexPath returns the file of the index of the viewer in block.
func IndexPath(block string) string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir != "" {
		dir = filepath.Join(dir, "wk")
	} else {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("wk-%d", os.Getuid()))
	}
	name := unsafeName.ReplaceAllString(block, "_")
	if name == "" {
		name = fmt.Sprintf("pid%d", os.Getpid())
	}
	return filepath.Join(dir, "diff-"+name+".json")
}

// ReadIndex reads the index of the viewer in block. It waits until the
// generation is more than after, or until the timeout.
func ReadIndex(block string, after int, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	for {
		b, err := os.ReadFile(IndexPath(block))
		if err == nil {
			var idx Index
			if json.Unmarshal(b, &idx) == nil && idx.Generation > after {
				return b, nil
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("timeout: no new render")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
