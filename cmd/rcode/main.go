// Command rcode makes "code ." work in every terminal, as if VS Code ran
// on the machine of the shell:
//
//   - In a terminal of VS Code, or on the machine of the screen, it runs
//     the real code.
//   - In a Rex pane of a remote host that Rex for Mac shows, it asks the
//     Mac with a program status report of the pane (OSC 7501). "rcode
//     watch" on the Mac follows the host's events, asks the user in a
//     dialog, and opens VS Code with Remote-SSH to that host. It also
//     records the request on the host, for the key of the "Open in VS
//     Code" action in Rex for Mac.
//   - In a Rex pane that Rex for iOS shows, it opens the folder in a Rex
//     file browser, and the files in the Rex file viewer, beside the
//     pane.
//
// Usage:
//
//	code [-g] PATH[:LINE]...       (rcode installed as "code" on PATH)
//	rcode code [-g] PATH[:LINE]... the same
//	rcode pending -block BLOCK     print and remove the request of a pane
//	rcode open [-server LABEL] [-request JSON] [-cwd DIR] [-dry-run]
//	                               open VS Code on this machine (the Mac)
//	rcode lua                      print the Rex config for the Mac
//	rcode where                    print what "code" would do here, and why
//	rcode watch -server LABEL      on the Mac: ask in a dialog, and open
//	                               VS Code, when "code" runs on that host
//	rcode plist -server LABEL      print a launchd agent for rcode watch
//
// See README.md for the setup and the security rules.
package main

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

//go:embed rcode.lua
var luaTemplate string

const (
	fsBrowser = "com.superlogical.fs.browser"
	// maxTargets is the most paths that one request can open.
	maxTargets = 10
	// pendingTTL is how long a request waits for the key in Rex for Mac.
	pendingTTL = 5 * time.Minute
)

var (
	// The checks for data from the remote host, as in cmd/aix.
	pathRE  = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]*$`)
	lineRE  = regexp.MustCompile(`^[1-9][0-9]{0,6}$`)
	hostRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	userRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	blockRE = regexp.MustCompile(`^block:[0-9a-f-]{36}$`)
)

func main() {
	args := os.Args[1:]
	var err error
	if filepath.Base(os.Args[0]) == "code" {
		err = cmdCode(args)
	} else if len(args) == 0 {
		usage()
	} else {
		switch args[0] {
		case "code":
			err = cmdCode(args[1:])
		case "pending":
			err = cmdPending(args[1:])
		case "open":
			err = cmdOpen(args[1:])
		case "lua":
			err = cmdLua(args[1:])
		case "where":
			err = cmdWhere()
		case "watch":
			err = cmdWatch(args[1:])
		case "plist":
			err = cmdPlist(args[1:])
		default:
			usage()
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "rcode: %s\n", clean(err.Error()))
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  code [-g] PATH[:LINE]...       (rcode installed as "code")
  rcode code [-g] PATH[:LINE]... open the paths in VS Code, wherever you are
  rcode pending -block BLOCK     print and remove the request of a Rex pane
  rcode open [-server LABEL] [-request JSON] [-cwd DIR] [-dry-run]
                                 open VS Code on this machine (Rex for Mac runs it)
  rcode lua                      print the Rex config for the Mac
  rcode where                    print what "code" would do here, and why
  rcode watch -server LABEL      on the Mac: ask, and open VS Code, when "code" runs on that Rex host
  rcode plist -server LABEL      on the Mac: print a launchd agent for rcode watch
`)
	os.Exit(2)
}

// A target is a path to open, with an optional line.
type target struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// A request is what "code" records on a remote host for Rex for Mac.
type request struct {
	Targets []target `json:"targets"`
	Time    int64    `json:"time"`
}

// The places where "code" can run.
type mode int

const (
	modeReal      mode = iota // run the real code
	modeRexBlocks             // Rex for iOS: file browser and viewer blocks
	modeMac                   // Rex for Mac shows a remote pane: a request
	modePlain                 // no Rex and no real code: print a hint
)

// env is what decides the mode. It is a struct so that tests can set it.
type env struct {
	goos           string
	inVSCode       bool   // a terminal of VS Code
	rexBlock       string // REX_BLOCK
	sshSession     bool   // SSH_CONNECTION or SSH_TTY
	gui            bool   // a local display (Linux)
	hasReal        bool   // the real code is on PATH
	clientPlatform string // the platform of the Rex app that owns the pane
}

func decide(e env) mode {
	if e.inVSCode && e.hasReal {
		return modeReal
	}
	if e.rexBlock == "" {
		if e.hasReal && !e.sshSession {
			return modeReal
		}
		return modePlain
	}
	switch e.clientPlatform {
	case "ios", "web":
		return modeRexBlocks
	}
	if e.hasReal && !e.sshSession && sameMachine(e) {
		return modeReal
	}
	return modeMac
}

// sameMachine reports whether the Rex app that shows the pane probably runs
// on this machine. Rex does not say it, so guess from the platforms: a
// macOS app and a shell on macOS are the same Mac. A Mac that shows a pane
// of another Mac is not found.
func sameMachine(e env) bool {
	switch e.goos {
	case "darwin":
		return e.clientPlatform == "macos" || e.clientPlatform == ""
	case "linux":
		return e.gui && (e.clientPlatform == "linux" || e.clientPlatform == "")
	case "windows":
		return e.clientPlatform == "windows" || e.clientPlatform == ""
	}
	return false
}

func (m mode) String() string {
	switch m {
	case modeReal:
		return "run the real code"
	case modeRexBlocks:
		return "open Rex blocks (file browser, file viewer) beside the pane"
	case modeMac:
		return "ask the Mac (rcode watch shows a dialog), and record the request for the key in Rex for Mac"
	default:
		return "print the vscode:// link"
	}
}

// detect finds the env of this terminal, and the session of the pane.
func detect() (env, string, string) {
	real := findReal()
	e := env{
		goos:       runtime.GOOS,
		inVSCode:   os.Getenv("TERM_PROGRAM") == "vscode" || os.Getenv("VSCODE_IPC_HOOK_CLI") != "",
		rexBlock:   os.Getenv("REX_BLOCK"),
		sshSession: os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "",
		gui:        os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "",
		hasReal:    real != "",
	}
	var sessionID string
	if e.rexBlock != "" && !(e.inVSCode && e.hasReal) {
		var err error
		e.clientPlatform, sessionID, err = rexPane(e.rexBlock)
		if err != nil {
			fmt.Fprintf(os.Stderr, "rcode: cannot ask Rex about this pane: %s\n", clean(err.Error()))
		}
		if p := os.Getenv("RCODE_CLIENT_PLATFORM"); p != "" {
			e.clientPlatform = p // for tests
		}
	}
	return e, sessionID, real
}

func cmdWhere() error {
	e, _, real := detect()
	fmt.Printf("os:               %s\n", e.goos)
	fmt.Printf("VS Code terminal: %v\n", e.inVSCode)
	fmt.Printf("ssh session:      %v\n", e.sshSession)
	fmt.Printf("real code:        %s\n", real)
	fmt.Printf("rex:              %s\n", rexPath())
	fmt.Printf("Rex pane:         %s\n", e.rexBlock)
	fmt.Printf("Rex app:          %s\n", e.clientPlatform)
	fmt.Printf("code would:       %s\n", decide(e))
	return nil
}

// cmdCode is "code": it opens the paths in the right place.
func cmdCode(args []string) error {
	e, sessionID, real := detect()
	m := decide(e)
	if m == modeReal {
		return execReal(real, args)
	}
	targets, err := parseCodeArgs(args)
	if err != nil {
		return err
	}
	switch m {
	case modeRexBlocks:
		return openRexBlocks(e.rexBlock, sessionID, targets)
	case modeMac:
		return requestMac(e.rexBlock, targets)
	default:
		return printPlain(targets)
	}
}

// parseCodeArgs turns the arguments of "code" into absolute targets. It
// knows the flags that make sense away from the real code.
func parseCodeArgs(args []string) ([]target, error) {
	goTo := false
	var paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			paths = append(paths, args[i+1:]...)
			i = len(args)
		case a == "-g" || a == "--goto":
			goTo = true
		case a == "-n" || a == "--new-window" || a == "-r" || a == "--reuse-window":
			// VS Code decides the window of a remote folder.
		case a == "-w" || a == "--wait":
			return nil, errors.New("--wait does not work from a remote pane")
		case strings.HasPrefix(a, "-"):
			return nil, fmt.Errorf("flag %s does not work from a remote pane", a)
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	if len(paths) > maxTargets {
		return nil, fmt.Errorf("at most %d paths", maxTargets)
	}
	var ts []target
	for _, p := range paths {
		t := target{Path: p}
		if goTo {
			if i := strings.LastIndex(p, ":"); i >= 0 && lineRE.MatchString(p[i+1:]) {
				t.Path = p[:i]
				t.Line, _ = strconv.Atoi(p[i+1:])
			}
		}
		abs, err := filepath.Abs(t.Path)
		if err != nil {
			return nil, err
		}
		t.Path = abs
		ts = append(ts, t)
	}
	return ts, nil
}

// Where the programs are when PATH does not have them, as for a command
// that Rex for Mac starts from an action.
var (
	codePaths = []string{
		"/usr/local/bin/code",
		"/opt/homebrew/bin/code",
		"/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code",
	}
	rexPaths = []string{
		"~/.local/bin/rex",
		"~/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex",
		"/opt/homebrew/bin/rex",
		"/usr/local/bin/rex",
		"/usr/bin/rex",
	}
)

// findReal returns the first "code" on PATH, or in codePaths, that is
// not rcode.
func findReal() string {
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	var cands []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir != "" {
			cands = append(cands, filepath.Join(dir, "code"))
		}
	}
	if runtime.GOOS == "darwin" {
		cands = append(cands, codePaths...)
	}
	for _, p := range cands {
		if !isExec(p) {
			continue
		}
		if r, err := filepath.EvalSymlinks(p); err == nil && r == self {
			continue
		}
		return p
	}
	return ""
}

// rexPath returns the rex command: on PATH, or in rexPaths.
func rexPath() string {
	if p, err := exec.LookPath("rex"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, p := range rexPaths {
		if strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, p[2:])
		}
		if isExec(p) {
			return p
		}
	}
	return "rex"
}

func isExec(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func execReal(real string, args []string) error {
	if real == "" {
		return errors.New("VS Code's code command is not on PATH")
	}
	return syscall.Exec(real, append([]string{"code"}, args...), os.Environ())
}

// rexPane returns the platform of the Rex app that owns the block, and the
// block's session.
func rexPane(block string) (platform, session string, err error) {
	var insp struct {
		SessionID string `json:"session_id"`
		Block     struct {
			Owner string `json:"owner"`
		} `json:"block"`
	}
	if err := rexJSON(&insp, "block", "inspect", block, "--json"); err != nil {
		return "", "", err
	}
	if insp.Block.Owner == "" {
		return "", insp.SessionID, nil
	}
	out, err := rexOutput("client", "ls", "--json")
	if err != nil {
		return "", insp.SessionID, err
	}
	p, err := clientPlatform(out, insp.Block.Owner)
	return p, insp.SessionID, err
}

// clientPlatform returns the platform of a client in the output of
// "rex client ls --json", such as macos or ios.
func clientPlatform(out []byte, id string) (string, error) {
	var cl struct {
		Clients []struct {
			ClientID string `json:"client_id"`
			Info     struct {
				Platform string `json:"platform"`
			} `json:"info"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(out, &cl); err != nil {
		return "", err
	}
	for _, c := range cl.Clients {
		if c.ClientID == id {
			return c.Info.Platform, nil
		}
	}
	return "", nil
}

func rexJSON(v any, args ...string) error {
	out, err := rexOutput(args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

func rexOutput(args ...string) ([]byte, error) {
	out, err := exec.Command(rexPath(), append([]string{"--autostart=false"}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("rex %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// openRexBlocks opens each folder in a Rex file browser and the files in
// the Rex file viewer, beside the pane. Rex for iOS has no VS Code.
func openRexBlocks(block, session string, ts []target) error {
	var files []map[string]string
	for _, t := range ts {
		st, err := os.Stat(t.Path)
		if err != nil {
			return err
		}
		if st.IsDir() {
			opts, _ := json.Marshal(map[string]string{"working_dir": t.Path})
			cmd := exec.Command(rexPath(), "block", "new", "-b", block, fsBrowser, string(opts))
			cmd.Stdout, cmd.Stderr = nil, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("rex block new: %w", err)
			}
			fmt.Printf("rcode: opened %s in a Rex file browser\n", t.Path)
			continue
		}
		files = append(files, map[string]string{
			"path": t.Path,
			"kind": "file",
		})
	}
	if len(files) == 0 {
		return nil
	}
	in, _ := json.Marshal(map[string]any{
		"opener": block,
		"items":  files,
	})
	cmd := exec.Command(rexPath(), "api", "call", "-s", session, "session.open_items", string(in))
	cmd.Stdout, cmd.Stderr = nil, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rex session.open_items: %w", err)
	}
	fmt.Printf("rcode: opened %d file(s) in the Rex file viewer\n", len(files))
	return nil
}

// pendingFile is where the request of a pane waits for Rex for Mac.
func pendingFile(block string) (string, error) {
	if !blockRE.MatchString(block) {
		return "", fmt.Errorf("bad block %q", block)
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "rcode", "pending", strings.TrimPrefix(block, "block:")+".json"), nil
}

// requestMac records the request for the "Open in VS Code" action of Rex
// for Mac, and tells the user to press its key.
//
// On a host that you trust, RCODE_AUTO_OPEN=1 and RCODE_SSH_HOST (the
// host as the Mac's ssh knows it) make it open VS Code at once with "rex
// open". That needs Remote Control in Rex for Mac, which lets the host do
// much more than this, and the host then chooses the ssh host. Do not set
// it on a host that you do not trust, such as a sandbox for agents.
func requestMac(block string, ts []target) error {
	f, err := pendingFile(block)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if err := checkTarget(t); err != nil {
			return err
		}
	}
	if os.Getenv("RCODE_AUTO_OPEN") == "1" {
		if err := rexOpen(os.Getenv("RCODE_SSH_HOST"), ts); err == nil {
			return nil
		} else {
			fmt.Fprintf(os.Stderr, "rcode: rex open: %s\n", clean(err.Error()))
		}
	}
	b, _ := json.Marshal(request{
		Targets: ts,
		Time:    time.Now().Unix(),
	})
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(f, b, 0o600); err != nil {
		return err
	}
	// Ask "rcode watch" on the Mac, through a program status report of
	// this terminal (OSC 7501).
	asked := false
	if seq, err := statusReport(ts); err != nil {
		fmt.Fprintf(os.Stderr, "rcode: %s\n", err)
	} else if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		_, err = tty.WriteString(seq)
		tty.Close()
		asked = err == nil
	}
	what := describe(ts)
	if asked {
		fmt.Printf("rcode: asked your Mac to open %s in VS Code. Confirm there (rcode watch), or press cmd+shift+o in Rex within %d minutes.\n",
			what, int(pendingTTL/time.Minute))
	} else {
		fmt.Printf("rcode: to open %s in VS Code on your Mac, press the key of \"Open in VS Code\" (cmd+shift+o) in Rex within %d minutes.\n",
			what, int(pendingTTL/time.Minute))
	}
	return nil
}

// The program status report (OSC 7501) that asks "rcode watch" on the
// Mac to open targets: state blocked, kind permission (it waits for the
// user), app rcode, and msg statusPrefix and the targets, as PATH or
// PATH:LINE, separated by spaces. Paths have no spaces (checkTarget).
// Rex removes the record at the next shell prompt.
const (
	statusApp    = "rcode"
	statusPrefix = "Open in VS Code: "
	// statusMaxMsg is the limit of msg in the protocol, decoded.
	statusMaxMsg = 2048
)

func statusReport(ts []target) (string, error) {
	var parts []string
	for _, t := range ts {
		p := t.Path
		if t.Line > 0 {
			p += ":" + strconv.Itoa(t.Line)
		}
		parts = append(parts, p)
	}
	msg := statusPrefix + strings.Join(parts, " ")
	if len(msg) > statusMaxMsg {
		return "", errors.New("the paths are too long to ask the Mac")
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("\x1b]7501;state=blocked:kind=permission:app=%s:id=%s/%x:msg=%s\x1b\\",
		statusApp, statusApp, id, base64.StdEncoding.EncodeToString([]byte(msg))), nil
}

// rexOpen asks the Rex app that owns the pane to open the VS Code URLs.
func rexOpen(sshHost string, ts []target) error {
	h, ok := endpointSSH("ssh://" + sshHost)
	if sshHost == "" || !ok {
		return fmt.Errorf("RCODE_SSH_HOST %q is not an ssh host", sshHost)
	}
	var urls []string
	for _, t := range ts {
		u, err := vscodeURL(h, t)
		if err != nil {
			return err
		}
		urls = append(urls, u)
	}
	out, err := exec.Command(rexPath(), append([]string{"open"}, urls...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
	}
	fmt.Printf("rcode: opened %s on %s in VS Code\n", describe(ts), h)
	return nil
}

func printPlain(ts []target) error {
	host, _ := os.Hostname()
	fmt.Println("rcode: VS Code is not on this machine. From your computer, open:")
	for _, t := range ts {
		u, err := vscodeURL(sshTarget{host: host}, t)
		if err != nil {
			return err
		}
		fmt.Printf("  %s\n", u)
	}
	return nil
}

// cmdPending prints the request of a pane as one line of JSON, or {} if
// there is none, and removes it. Rex for Mac runs it on the remote host.
func cmdPending(args []string) error {
	fs := flag.NewFlagSet("pending", flag.ContinueOnError)
	block := fs.String("block", "", "the Rex block of the pane")
	if err := fs.Parse(args); err != nil {
		return err
	}
	f, err := pendingFile(*block)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(f)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("{}")
		return nil
	}
	if err != nil {
		return err
	}
	os.Remove(f)
	var r request
	if err := json.Unmarshal(b, &r); err != nil || time.Since(time.Unix(r.Time, 0)) > pendingTTL {
		fmt.Println("{}")
		return nil
	}
	fmt.Println(strings.TrimSpace(string(b)))
	return nil
}

// cmdOpen opens VS Code on this machine. Rex for Mac runs it from the
// "Open in VS Code" action, after a key press of the user.
//
// The remote host is not trusted: -request and -cwd come from it, so each
// path is checked. The ssh host comes only from this machine: from
// ~/.config/rcode/hosts, or from the endpoints of the host -server in
// "rex hosts list" (the host list of this Mac).
func cmdOpen(args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	server := fs.String("server", "", "the label of the Rex host of the pane; empty for a pane of this machine")
	req := fs.String("request", "", "the output of rcode pending on the host (not trusted)")
	cwd := fs.String("cwd", "", "the working directory of the pane (not trusted)")
	dryRun := fs.Bool("dry-run", false, "print the URL or command, and do not open it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ts, err := targetsFrom(*req, *cwd)
	if err != nil {
		return err
	}
	if *server == "" {
		// A pane of this machine: the real code.
		real := findReal()
		if real == "" {
			return errors.New("VS Code's code command is not on PATH")
		}
		cargs := []string{}
		for _, t := range ts {
			if t.Line > 0 {
				cargs = append(cargs, "-g", fmt.Sprintf("%s:%d", t.Path, t.Line))
			} else {
				cargs = append(cargs, t.Path)
			}
		}
		if *dryRun {
			fmt.Println(real, strings.Join(cargs, " "))
			return nil
		}
		if out, err := exec.Command(real, cargs...).CombinedOutput(); err != nil {
			return fmt.Errorf("code: %v: %s", err, out)
		}
		fmt.Printf("opened %s in VS Code\n", clean(describe(ts)))
		return nil
	}
	host, err := resolveHost(*server)
	if err != nil {
		return err
	}
	for _, t := range ts {
		u, err := vscodeURL(host, t)
		if err != nil {
			return err
		}
		if *dryRun {
			fmt.Println(u)
			continue
		}
		if err := openURL(u); err != nil {
			return err
		}
	}
	if !*dryRun {
		fmt.Printf("opened %s on %s in VS Code\n", clean(describe(ts)), host)
	}
	return nil
}

func describe(ts []target) string {
	if len(ts) == 1 {
		return ts[0].Path
	}
	return fmt.Sprintf("%s and %d more", ts[0].Path, len(ts)-1)
}

// targetsFrom checks the request from the remote host, or else uses the
// working directory of the pane.
func targetsFrom(req, cwd string) ([]target, error) {
	req = strings.TrimSpace(req)
	if req != "" && req != "{}" {
		var r request
		dec := json.NewDecoder(strings.NewReader(req))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("bad request from the host: %v", err)
		}
		if len(r.Targets) == 0 || len(r.Targets) > maxTargets {
			return nil, fmt.Errorf("bad request from the host: %d targets", len(r.Targets))
		}
		if time.Since(time.Unix(r.Time, 0)) > pendingTTL {
			return nil, errors.New("the request from the host is too old")
		}
		for _, t := range r.Targets {
			if err := checkTarget(t); err != nil {
				return nil, err
			}
		}
		return r.Targets, nil
	}
	if cwd == "" {
		return nil, errors.New("no request and no working directory for this pane")
	}
	if strings.HasPrefix(cwd, "file://") {
		u, err := url.Parse(cwd)
		if err != nil {
			return nil, fmt.Errorf("bad working directory %q", cwd)
		}
		cwd = u.Path
	}
	t := target{Path: cwd}
	if err := checkTarget(t); err != nil {
		return nil, err
	}
	return []target{t}, nil
}

func checkTarget(t target) error {
	p := t.Path
	if len(p) > 4096 || !pathRE.MatchString(p) {
		return fmt.Errorf("bad path %q (rcode takes only A-Z a-z 0-9 . _ / @ + -)", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("bad path %q", p)
		}
	}
	if t.Line < 0 || t.Line > 9999999 {
		return fmt.Errorf("bad line %d", t.Line)
	}
	return nil
}

// sshTarget is the ssh host that VS Code Remote-SSH connects to.
type sshTarget struct {
	user, host string
	port       int
}

func (s sshTarget) String() string {
	h := s.host
	if s.user != "" {
		h = s.user + "@" + h
	}
	if s.port != 0 {
		h += ":" + strconv.Itoa(s.port)
	}
	return h
}

// authority is the part of a VS Code remote URL after "ssh-remote+".
// Remote-SSH takes a host (an alias of ~/.ssh/config, or user@host), or
// a hex-encoded JSON object for a port.
func (s sshTarget) authority() string {
	if s.port == 0 {
		if s.user != "" {
			return s.user + "@" + s.host
		}
		return s.host
	}
	m := map[string]any{
		"hostName": s.host,
		"port":     s.port,
	}
	if s.user != "" {
		m["user"] = s.user
	}
	b, _ := json.Marshal(m)
	return hex.EncodeToString(b)
}

func vscodeURL(h sshTarget, t target) (string, error) {
	if !hostRE.MatchString(h.host) || (h.user != "" && !userRE.MatchString(h.user)) {
		return "", fmt.Errorf("bad ssh host %q", h.String())
	}
	if err := checkTarget(t); err != nil {
		return "", err
	}
	p := t.Path
	if t.Line > 0 {
		p += ":" + strconv.Itoa(t.Line)
	}
	u := url.URL{
		Scheme: "vscode",
		Host:   "vscode-remote",
		Path:   "/ssh-remote+" + h.authority() + p,
	}
	return u.String(), nil
}

// resolveHost finds the ssh host of a Rex host label, on this machine
// only: ~/.config/rcode/hosts ("LABEL SSHHOST" lines), or else the first
// endpoint of the host in "rex hosts list".
func resolveHost(label string) (sshTarget, error) {
	if dir, err := os.UserConfigDir(); err == nil {
		if h, ok, err := hostFromFile(filepath.Join(dir, "rcode", "hosts"), label); err != nil {
			return sshTarget{}, err
		} else if ok {
			return h, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		// os.UserConfigDir is ~/Library/Application Support on macOS.
		if h, ok, err := hostFromFile(filepath.Join(home, ".config", "rcode", "hosts"), label); err != nil {
			return sshTarget{}, err
		} else if ok {
			return h, nil
		}
	}
	var list struct {
		Hosts []struct {
			ID        string   `json:"id"`
			Label     string   `json:"label"`
			Endpoint  string   `json:"endpoint"`
			Endpoints []string `json:"endpoints"`
		} `json:"hosts"`
	}
	if err := rexJSON(&list, "hosts", "list", "--json"); err != nil {
		return sshTarget{}, err
	}
	var labels []string
	for _, h := range list.Hosts {
		labels = append(labels, h.Label)
		if !strings.EqualFold(h.Label, label) && h.ID != label {
			continue
		}
		eps := h.Endpoints
		if h.Endpoint != "" {
			eps = append([]string{h.Endpoint}, eps...)
		}
		for _, ep := range eps {
			if t, ok := endpointSSH(ep); ok {
				return t, nil
			}
		}
		return sshTarget{}, fmt.Errorf("Rex host %q has no endpoint that ssh can reach; add \"%s SSHHOST\" to ~/.config/rcode/hosts", label, label)
	}
	return sshTarget{}, fmt.Errorf("no Rex host %q on this machine (hosts: %s); add \"%s SSHHOST\" to ~/.config/rcode/hosts", label, strings.Join(labels, ", "), label)
}

func hostFromFile(file, label string) (sshTarget, bool, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return sshTarget{}, false, nil
	}
	if err != nil {
		return sshTarget{}, false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.HasPrefix(f[0], "#") || !strings.EqualFold(f[0], label) {
			continue
		}
		t, ok := endpointSSH("ssh://" + f[1])
		if !ok {
			return sshTarget{}, false, fmt.Errorf("%s: bad ssh host %q", file, f[1])
		}
		return t, true, nil
	}
	return sshTarget{}, false, nil
}

// endpointSSH turns a Rex endpoint into an ssh host. An ssh:// endpoint
// gives its user, host and port. A tailnet name (Rex's built-in
// Tailscale) gives the name, for ssh on that name. A Unix socket gives
// nothing.
func endpointSSH(ep string) (sshTarget, bool) {
	if !strings.Contains(ep, "://") {
		ep = "tailnet://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil {
		return sshTarget{}, false
	}
	var t sshTarget
	switch u.Scheme {
	case "ssh":
		if u.User != nil {
			t.user = u.User.Username()
		}
		if p := u.Port(); p != "" && p != "22" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				return sshTarget{}, false
			}
			t.port = n
		}
	case "tailnet", "http", "https":
		// Rex's port is not ssh's port.
	default:
		return sshTarget{}, false
	}
	t.host = strings.TrimSuffix(u.Hostname(), ".")
	if !hostRE.MatchString(t.host) || (t.user != "" && !userRE.MatchString(t.user)) {
		return sshTarget{}, false
	}
	return t, true
}

func openURL(u string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if out, err := exec.Command(opener, u).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v: %s", opener, err, bytes.TrimSpace(out))
	}
	return nil
}

// cmdLua prints the Rex config for the Mac, with the path of this rcode.
func cmdLua(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if len(args) == 1 {
		self = args[0]
	}
	fmt.Print(strings.Replace(luaTemplate, `"@RCODE@"`, luaQuote(self), 1))
	return nil
}

// luaQuote returns s as a Lua string literal.
func luaQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\%03d", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// clean returns s with each control and format character as \u and its
// code, as in cmd/aix.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
