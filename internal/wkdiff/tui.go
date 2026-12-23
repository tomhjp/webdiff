package wkdiff

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/term"
)

// This file is a small full-screen terminal UI for the panes in floating
// layers: the button bar, the comment box, and the comment view. They do
// not scroll much, so they can use the alternate screen and mouse
// reporting (taps), unlike the diff view.

type inputKind int

const (
	inKey inputKind = iota
	inTap
	inWheel
	inPaste
	inResize
)

type input struct {
	kind inputKind
	key  string // "enter", "esc", "backspace", "up", "ctrl+c", or one character
	x, y int    // cells from 0, for inTap and inWheel
	dy   int    // -1 up, +1 down, for inWheel
	text string // for inPaste
}

type tui struct {
	fd     int
	old    *term.State // the terminal state to restore, if openTUI set it
	out    io.Writer
	w, h   int
	inputs chan input
	stop   func()
}

// stdinBytes reads stdin in one goroutine, until stdin ends.
func stdinBytes() <-chan []byte {
	ch := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(ch)
				return
			}
			ch <- append([]byte(nil), buf[:n]...)
		}
	}()
	return ch
}

// openTUI puts the terminal in raw mode and starts a full-screen UI.
func openTUI() (*tui, error) {
	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	t := newTUI(stdinBytes())
	t.fd, t.old = fd, old
	return t, nil
}

// newTUI starts a full-screen UI on a terminal that is in raw mode
// already, with the bytes of stdin from in. It stops reading in when it
// closes, so that the caller can read in again.
func newTUI(in <-chan []byte) *tui {
	t := &tui{
		out:    os.Stdout,
		inputs: make(chan input, 64),
	}
	// Alternate screen, no cursor, taps in SGR form, bracketed paste.
	io.WriteString(t.out, "\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[?2004h")
	t.size()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	done := make(chan struct{})
	t.stop = func() {
		signal.Stop(winch)
		close(done)
	}
	send := func(e input) bool {
		select {
		case t.inputs <- e:
			return true
		case <-done:
			return false
		}
	}
	go func() {
		var pending []byte
		for {
			select {
			case <-winch:
				if !send(input{kind: inResize}) {
					return
				}
			case b, ok := <-in:
				if !ok {
					close(t.inputs)
					return
				}
				var evs []input
				evs, pending = parseInput(append(pending, b...))
				for _, e := range evs {
					if !send(e) {
						return
					}
				}
			case <-done:
				return
			}
		}
	}()
	return t
}

func (t *tui) close() {
	t.stop()
	io.WriteString(t.out, "\x1b[?2004l\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[?1049l")
	if t.old != nil {
		term.Restore(t.fd, t.old)
	}
}

func (t *tui) size() {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		w, h = 80, 24
	}
	t.w, t.h = w, h
}

// draw shows rows from the top of the screen, in one synchronized update.
func (t *tui) draw(rows []string) {
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	for i := 0; i < t.h; i++ {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m\x1b[2K", i+1)
		if i < len(rows) {
			b.WriteString(rows[i])
		}
		b.WriteString("\x1b[0m")
	}
	b.WriteString("\x1b[?2026l")
	io.WriteString(t.out, b.String())
}

// parseInput reads the inputs in b, and returns the bytes of an input
// that is not complete yet.
func parseInput(b []byte) ([]input, []byte) {
	var out []input
	key := func(k string) {
		out = append(out, input{
			kind: inKey,
			key:  k,
		})
	}
	for len(b) > 0 {
		c := b[0]
		switch {
		case c == 0x1b:
			if len(b) == 1 {
				key("esc")
				b = b[1:]
				continue
			}
			if b[1] == 'O' {
				// SS3: F1 to F4, and the arrows and home and end of
				// some terminals.
				if len(b) == 2 {
					return out, b
				}
				if k, ok := ss3Keys[b[2]]; ok {
					key(k)
				}
				b = b[3:]
				continue
			}
			if b[1] != '[' {
				key("esc")
				b = b[1:]
				continue
			}
			s := string(b)
			if strings.HasPrefix(s, "\x1b[200~") {
				end := strings.Index(s, "\x1b[201~")
				if end < 0 {
					return out, b
				}
				out = append(out, input{
					kind: inPaste,
					text: s[len("\x1b[200~"):end],
				})
				b = b[end+len("\x1b[201~"):]
				continue
			}
			// A CSI sequence: find its final byte.
			j := 2
			for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
				j++
			}
			if j >= len(b) {
				return out, b
			}
			params, final := string(b[2:j]), b[j]
			b = b[j+1:]
			if strings.HasPrefix(params, "<") && (final == 'M' || final == 'm') {
				f := strings.Split(params[1:], ";")
				if len(f) != 3 {
					continue
				}
				btn, _ := strconv.Atoi(f[0])
				x, _ := strconv.Atoi(f[1])
				y, _ := strconv.Atoi(f[2])
				switch {
				case btn&64 != 0 && final == 'M':
					dy := -1
					if btn&1 == 1 {
						dy = 1
					}
					out = append(out, input{
						kind: inWheel,
						x:    x - 1,
						y:    y - 1,
						dy:   dy,
					})
				case btn&3 == 0 && btn&32 == 0 && final == 'm':
					// A tap is a press and a release; act on the
					// release, as buttons do.
					out = append(out, input{
						kind: inTap,
						x:    x - 1,
						y:    y - 1,
					})
				}
				continue
			}
			switch final {
			case 'A':
				key("up")
			case 'B':
				key("down")
			case 'C':
				key("right")
			case 'D':
				key("left")
			case 'H':
				key("home")
			case 'F':
				key("end")
			case 'P', 'Q', 'R', 'S':
				// F1 to F4 with a modifier ("1;2P").
				key(ss3Keys[final])
			case '~':
				switch params {
				case "11":
					key("f1")
				case "12":
					key("f2")
				case "13":
					key("f3")
				case "14":
					key("f4")
				case "1", "7":
					key("home")
				case "4", "8":
					key("end")
				case "5":
					key("pgup")
				case "6":
					key("pgdown")
				case "3":
					key("delete")
				}
			}
		case c == '\r' || c == '\n':
			key("enter")
			b = b[1:]
		case c == 0x7f || c == 0x08:
			key("backspace")
			b = b[1:]
		case c == 0x03:
			key("ctrl+c")
			b = b[1:]
		case c == 0x15:
			key("ctrl+u")
			b = b[1:]
		case c == 0x04:
			key("ctrl+d")
			b = b[1:]
		case c == 0x0e:
			key("ctrl+n")
			b = b[1:]
		case c == 0x10:
			key("ctrl+p")
			b = b[1:]
		case c == '\t':
			key("tab")
			b = b[1:]
		case c < 0x20:
			b = b[1:]
		default:
			if !utf8.FullRune(b) {
				return out, b
			}
			r, size := utf8.DecodeRune(b)
			key(string(r))
			b = b[size:]
		}
	}
	return out, nil
}

// ss3Keys are the keys of the SS3 sequences (ESC O and a byte).
var ss3Keys = map[byte]string{
	'P': "f1",
	'Q': "f2",
	'R': "f3",
	'S': "f4",
	'A': "up",
	'B': "down",
	'C': "right",
	'D': "left",
	'H': "home",
	'F': "end",
}

// button is a place on the screen that does something when tapped.
type button struct {
	y, x0, x1 int // the row, and the columns [x0, x1)
	action    string
	arg       string
}

func hit(buttons []button, x, y int) (button, bool) {
	for _, b := range buttons {
		if y == b.y && x >= b.x0 && x < b.x1 {
			return b, true
		}
	}
	return button{}, false
}

// rowBuilder lays out cells and buttons in one row.
type rowBuilder struct {
	cells   []cell
	buttons []button
	y       int
}

func (r *rowBuilder) add(cs []cell) {
	r.cells = append(r.cells, cs...)
}

func (r *rowBuilder) button(label string, st Style, action, arg string) {
	x0 := cellsWidth(r.cells)
	r.add(text(label, st))
	r.buttons = append(r.buttons, button{
		y:      r.y,
		x0:     x0,
		x1:     cellsWidth(r.cells),
		action: action,
		arg:    arg,
	})
}
