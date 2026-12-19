// Command robo is the CLI of robo, webdiff for Rex only
// (docs/robo/README.md).
//
//	robo diff [flags] [dir]      the diff viewer
//	robo nav [flags] [dir]       the navigator of the changes (iOS)
//	robo diff-index [flags] block  print the row index of a viewer
//	robo rex-lua                 print the Rex Lua config
package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tomhjp/webdiff/internal/robodiff"
)

//go:embed robo.lua
var roboLua string

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  robo diff [flags] [dir]        show the diff of a checkout in the terminal
  robo nav [flags] [dir]         the changes of the branch: commits and files, with a pane for a file
  robo diff-index [flags] block  print the row index of the viewer in a Rex block
  robo rex-lua                   print the Rex Lua config (save it as ~/.config/rex/robo.lua)
`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var err error
	switch os.Args[1] {
	case "diff":
		err = diffCmd(ctx, os.Args[2:])
	case "nav":
		err = navCmd(ctx, os.Args[2:])
	case "diff-index":
		err = diffIndexCmd(os.Args[2:])
	case "rex-lua":
		fmt.Print(roboLua)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "robo:", err)
		os.Exit(1)
	}
}

func diffCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	scope := fs.String("scope", "uncommitted", "uncommitted, branch, or commit")
	base := fs.String("base", "", "base of the branch scope (default: the default branch)")
	layout := fs.String("layout", "auto", "auto, desktop, or mobile (auto: mobile under 90 columns)")
	noFilter := fs.Bool("no-delta", false, "use the colors of git, not the delta config")
	print := fs.Bool("print", false, "print one time to stdout, and exit")
	width := fs.Int("width", 0, "width for -print (default: $COLUMNS, else 100)")
	logFile := fs.String("log", "", "file for a debug log")
	agent := fs.String("agent", "", "Rex block of the agent that gets the comments")
	topPad := fs.Int("top-pad", 0, "blank rows at the top, under a floating button bar")
	tui := fs.Bool("tui", false, "full-screen view (it draws and scrolls itself) instead of the scrollback")
	commit := fs.String("commit", "", "the commit of -scope commit (default HEAD)")
	file := fs.String("file", "", "show only this file")
	oldFile := fs.String("old-file", "", "the old name of -file, for a rename")
	focus := fs.String("focus", "", "show the whole diff, from the heading of this file")
	client := fs.String("client", "", "the Rex app that opened the view: with Remote Control, robo scrolls it to the top")
	wheel := fs.Int("wheel", 1, "rows for one wheel step, with -tui")
	fs.Parse(args)

	sc, err := robodiff.ParseScope(*scope)
	if err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	var logger *log.Logger
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		logger = log.New(f, "", log.LstdFlags|log.Lmicroseconds)
	} else if *client != "" {
		logger = defaultLog("diff")
	}
	return robodiff.View(ctx, robodiff.Config{
		Dir:      dir,
		Scope:    sc,
		Base:     *base,
		Layout:   *layout,
		NoFilter: *noFilter,
		Print:    *print,
		Width:    *width,
		Log:      logger,
		Agent:    *agent,
		TopPad:   *topPad,
		TUI:      *tui,
		Commit:   *commit,
		File:     *file,
		OldFile:  *oldFile,
		Focus:    *focus,
		Client:   *client,
		Wheel:    *wheel,
	})
}

func diffIndexCmd(args []string) error {
	fs := flag.NewFlagSet("diff-index", flag.ExitOnError)
	after := fs.Int("after", 0, "wait for a render with a generation above this")
	timeout := fs.Duration("timeout", 5*time.Second, "how long to wait")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: robo diff-index [flags] block")
	}
	b, err := robodiff.ReadIndex(fs.Arg(0), *after, *timeout)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func navCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("nav", flag.ExitOnError)
	base := fs.String("base", "", "the base branch (default: the default branch)")
	agent := fs.String("agent", "", "Rex block of the agent that gets the comments")
	client := fs.String("client", "", "the Rex app that opened the navigator: with Remote Control, robo shows the panes it opens")
	fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := defaultLog("nav")
	return robodiff.Nav(ctx, robodiff.NavConfig{
		Dir:    dir,
		Base:   *base,
		Agent:  *agent,
		Client: *client,
		Log:    logger.Printf,
	})
}

// defaultLog returns a logger to robo.log beside the index files
// ($XDG_RUNTIME_DIR/robo), for the panes that robo opens.
func defaultLog(prefix string) *log.Logger {
	p := filepath.Join(filepath.Dir(robodiff.IndexPath("x")), "robo.log")
	os.MkdirAll(filepath.Dir(p), 0o700)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return log.New(io.Discard, "", 0)
	}
	return log.New(f, fmt.Sprintf("%s %d ", prefix, os.Getpid()), log.LstdFlags|log.Lmicroseconds)
}
