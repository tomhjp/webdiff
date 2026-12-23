// Command wk is the CLI of wk, webdiff for Rex only
// (docs/wk/README.md).
//
//	wk [flags] [name]            start work on a branch, or ask in a repo (see workCmd)
//	wk context [dir]             print the issue and pull request of the branch, for an agent
//	wk diff [flags] [dir]        the diff viewer
//	wk nav [flags] [dir]         the navigator of the changes (iOS)
//	wk diff-index [flags] block  print the row index of a viewer
//	wk rex-lua                   print the Rex Lua config
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tomhjp/webdiff/internal/wkdiff"
)

//go:embed wk.lua
var wkLua string

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  wk [flags] [name]            start work on a branch: a worktree, and a Rex session with the agent and the diff
                               name: an issue or a pull request (123, owner/repo#123, or a URL),
                               a topic (the branch tomhjp/<topic>), or a branch with a slash
                               no name, or corp, oss, tailscale, tb (-ask-repos): a new session to
                               ask questions in that repo (~/ai/<repo>), with no worktree and no diff
  wk context [dir]             print the issue and the pull request of the branch, for an agent
  wk diff [flags] [dir]        show the diff of a checkout in the terminal
  wk nav [flags] [dir]         the changes of the branch: commits and files, with a pane for a file
  wk diff-index [flags] block  print the row index of the viewer in a Rex block
  wk rex-lua                   print the Rex Lua config (save it as ~/.config/rex/wk.lua)
`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		// No name: a session to ask questions in this repo.
		os.Args = append(os.Args, "--")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	// SIGUSR1 asks wk diff and wk nav to start again with the binary
	// that is on disk now (deploy/restart-wk.sh). Take it from the
	// start, so that it does not stop the process.
	restart := make(chan os.Signal, 1)
	signal.Notify(restart, syscall.SIGUSR1)
	var err error
	switch os.Args[1] {
	case "diff":
		err = diffCmd(ctx, os.Args[2:], restart)
	case "nav":
		err = navCmd(ctx, os.Args[2:], restart)
	case "diff-index":
		err = diffIndexCmd(os.Args[2:])
	case "rex-lua":
		fmt.Print(wkLua)
	case "context":
		err = contextCmd(os.Args[2:])
	case "help", "-h", "-help", "--help":
		usage()
	default:
		err = workCmd(ctx, os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wk:", err)
		os.Exit(1)
	}
}

func diffCmd(ctx context.Context, args []string, restart <-chan os.Signal) error {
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
	client := fs.String("client", "", "the Rex app that opened the view: with Remote Control, wk scrolls it to the top")
	wheel := fs.Int("wheel", 1, "rows for one wheel step, with -tui")
	fs.Parse(args)

	sc, err := wkdiff.ParseScope(*scope)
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
	err = wkdiff.View(ctx, wkdiff.Config{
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
		Restart:  restart,
	})
	return reexec(err, "diff", fs)
}

func diffIndexCmd(args []string) error {
	fs := flag.NewFlagSet("diff-index", flag.ExitOnError)
	after := fs.Int("after", 0, "wait for a render with a generation above this")
	timeout := fs.Duration("timeout", 5*time.Second, "how long to wait")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: wk diff-index [flags] block")
	}
	b, err := wkdiff.ReadIndex(fs.Arg(0), *after, *timeout)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func navCmd(ctx context.Context, args []string, restart <-chan os.Signal) error {
	fs := flag.NewFlagSet("nav", flag.ExitOnError)
	base := fs.String("base", "", "the base branch (default: the default branch)")
	agent := fs.String("agent", "", "Rex block of the agent that gets the comments")
	client := fs.String("client", "", "the Rex app that opened the navigator: with Remote Control, wk shows the panes it opens")
	background := fs.Bool("background", false, "do not show the navigator when it starts")
	restore := fs.String("restore", "", "the state of the navigator before a restart (from wk itself)")
	fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := defaultLog("nav")
	err := wkdiff.Nav(ctx, wkdiff.NavConfig{
		Dir:        dir,
		Base:       *base,
		Agent:      *agent,
		Client:     *client,
		Background: *background,
		Restart:    restart,
		Restore:    *restore,
		Log:        logger.Printf,
	})
	return reexec(err, "nav", fs)
}

// reexec starts the binary that is on disk now in place of this process
// (exec), if err is a *wkdiff.RestartError. The new process gets the
// flags that the user set in fs, with the values of the error in their
// place, and the same arguments. Else reexec returns err.
func reexec(err error, sub string, fs *flag.FlagSet) error {
	var re *wkdiff.RestartError
	if !errors.As(err, &re) {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	argv := restartArgv(exe, sub, fs, re.Flags)
	defaultLog(sub).Printf("%s: exec %q", wkdiff.RestartMarker, argv)
	return syscall.Exec(exe, argv, os.Environ())
}

// restartArgv returns the argv of reexec. It sets each flag one time, so
// that the argv does not grow at each restart.
func restartArgv(exe, sub string, fs *flag.FlagSet, flags map[string]string) []string {
	vals := map[string]string{}
	fs.Visit(func(f *flag.Flag) {
		vals[f.Name] = f.Value.String()
	})
	for k, v := range flags {
		if fs.Lookup(k) != nil {
			vals[k] = v
		}
	}
	argv := []string{exe, sub}
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		argv = append(argv, "-"+k+"="+vals[k])
	}
	if fs.NArg() > 0 {
		argv = append(argv, "--")
		argv = append(argv, fs.Args()...)
	}
	return argv
}

// workCmd starts work on a branch, as the "+ worktree" of webdiff does.
// The name is an issue or a pull request (see wkdiff.Work), a topic
// (letters, digits, and dashes) for the branch <prefix><topic>, or a
// branch name with a slash. wk makes the managed worktree of the branch
// as webdiff does, from the repo of the current directory: a new branch
// from the latest main of the remote, or the branch if it is there
// already (local or on the remote). It does not need webdiff. Then wk
// opens a Rex session in the worktree, with the agent in the first pane
// and the diff in a pane beside it, and asks the app to show the session
// (with Remote Control, unless -switch=false). Flags can come before or
// after the name.
//
// With no name, or a name of -ask-repos (corp, oss, tailscale, tb), wk
// opens a new session to ask questions in the main repo (~/ai/<repo>,
// or the main repo of the current directory for no name): no worktree,
// and no diff pane.
func workCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wk", flag.ExitOnError)
	fs.Usage = usage
	agent := fs.String("agent", "pi", "the command of the agent in the first pane")
	prefix := fs.String("prefix", "tomhjp/", "the prefix of the branch of a topic")
	client := fs.String("client", "", "the Rex app to switch to the session (default: the app of this pane)")
	repos := fs.String("repos", envOr("WK_REPOS", "tailscale/corp,tailscale/tailscale"), "the GitHub repos to use, in order, if there is no repo here, or it does not have the issue or pull request of a number ($WK_REPOS)")
	root := fs.String("root", envOr("WK_ROOT", filepath.Join(home(), "ai")), "the code directory, where wk also looks for the repos ($WK_ROOT)")
	askRepos := fs.String("ask-repos", envOr("WK_ASK_REPOS", "corp,oss=tailscale,tailscale,tb"), "the names that start a session to ask questions in a repo of the code directory, with no worktree and no diff: name, or name=directory ($WK_ASK_REPOS)")
	switchApp := fs.Bool("switch", true, "ask the app to show the session")
	jsonOut := fs.Bool("json", false, "print the result as JSON (the messages go to stderr)")
	var names []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			break
		}
		names = append(names, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(names) > 1 {
		usage()
	}
	if len(names) == 0 {
		names = []string{""}
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	var out io.Writer = os.Stdout
	if *jsonOut {
		out = os.Stderr
	}
	var repoList []string
	for _, r := range strings.Split(*repos, ",") {
		if r = strings.TrimSpace(r); r != "" {
			repoList = append(repoList, r)
		}
	}
	res, err := wkdiff.Work(ctx, wkdiff.WorkConfig{
		Name:     names[0],
		Dir:      ".",
		Prefix:   *prefix,
		Agent:    *agent,
		Client:   *client,
		Repos:    repoList,
		AskRepos: parseAskRepos(*askRepos),
		Root:     *root,
		Switch:   *switchApp,
		Bin:      bin,
		Out:      out,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return json.NewEncoder(os.Stdout).Encode(res)
	}
	return nil
}

// parseAskRepos reads -ask-repos: "corp,oss=tailscale" maps corp to the
// directory corp, and oss to tailscale.
func parseAskRepos(s string) map[string]string {
	m := map[string]string{}
	for _, item := range strings.Split(s, ",") {
		name, dir, ok := strings.Cut(strings.TrimSpace(item), "=")
		if !ok {
			dir = name
		}
		if name = strings.TrimSpace(name); name != "" {
			m[name] = strings.TrimSpace(dir)
		}
	}
	return m
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// contextCmd prints the context of the branch of a checkout for an
// agent (wkdiff.Context), or nothing. The pi extension and the Claude
// Code hook in agent-context/ run it.
func contextCmd(args []string) error {
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	text, err := wkdiff.Context(dir)
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

// defaultLog returns a logger to wk.log beside the index files
// ($XDG_RUNTIME_DIR/wk), for the panes that wk opens.
func defaultLog(prefix string) *log.Logger {
	p := filepath.Join(filepath.Dir(wkdiff.IndexPath("x")), "wk.log")
	os.MkdirAll(filepath.Dir(p), 0o700)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return log.New(io.Discard, "", 0)
	}
	return log.New(f, fmt.Sprintf("%s %d ", prefix, os.Getpid()), log.LstdFlags|log.Lmicroseconds)
}
