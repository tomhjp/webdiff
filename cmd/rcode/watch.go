package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// cmdWatch runs on the Mac. It follows the events of the Rex host
// -server, and when "code" in a pane of that host asks to open paths
// (a program status report, see statusReport), it asks the user in a
// dialog of macOS, and opens VS Code if the user clicks Open.
//
// The host is not trusted. From an event, rcode takes only the paths,
// and checks them. The label in the dialog and the ssh host come from
// this Mac. The connection goes from the Mac to the host ("rex -S LABEL
// events"); rcode opens no listener.
func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	server := fs.String("server", "", "the label of the Rex host, as in rex hosts list (required)")
	dryRun := fs.Bool("dry-run", false, "print each request and its URLs; ask nothing and open nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" {
		return errors.New("usage: rcode watch -server LABEL [-dry-run]")
	}
	host, err := resolveHost(*server)
	if err != nil {
		return err
	}
	w := &watcher{
		label:  *server,
		host:   host,
		dryRun: *dryRun,
		asks:   make(chan []target, 1),
	}
	go w.askLoop()
	log.SetFlags(log.LstdFlags)
	log.Printf("rcode watch: following %s (ssh %s)", *server, host)
	backoff := time.Second
	for {
		start := time.Now()
		err := w.follow()
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		log.Printf("rcode watch: events of %s ended: %v; again in %v", *server, err, backoff)
		time.Sleep(backoff)
		backoff = min(2*backoff, 30*time.Second)
	}
}

type watcher struct {
	label  string    // the Mac's label of the host
	host   sshTarget // from the Mac
	dryRun bool
	asks   chan []target // one waits while a dialog is open; more are dropped
}

// follow reads the events of the host until "rex events" ends.
func (w *watcher) follow() error {
	cmd := exec.Command(rexPath(), "-S", w.label, "events", "--all", "--json")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	w.read(out)
	return cmd.Wait()
}

func (w *watcher) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		ts, ok := parseOpenEvent(sc.Bytes())
		if !ok {
			continue
		}
		select {
		case w.asks <- ts:
		default:
			log.Printf("rcode watch: a request came while one waits; dropped")
		}
	}
}

// askLoop asks the user about one request at a time, with a pause after
// each, so that the host cannot fill the screen with dialogs.
func (w *watcher) askLoop() {
	var last string
	var lastAt time.Time
	for ts := range w.asks {
		key := fmt.Sprint(ts)
		if key == last && time.Since(lastAt) < 10*time.Second {
			continue // the same request again
		}
		last, lastAt = key, time.Now()
		var urls []string
		for _, t := range ts {
			u, err := vscodeURL(w.host, t)
			if err != nil {
				log.Printf("rcode watch: %v", err)
				urls = nil
				break
			}
			urls = append(urls, u)
		}
		if urls == nil {
			continue
		}
		if w.dryRun {
			fmt.Printf("request from %s: %s\n", w.label, strings.Join(urls, " "))
			continue
		}
		ok, err := confirm(w.label, w.host, ts)
		if err != nil {
			log.Printf("rcode watch: dialog: %v", err)
		}
		if ok {
			for _, u := range urls {
				if err := openURL(u); err != nil {
					log.Printf("rcode watch: %v", err)
				}
			}
			log.Printf("rcode watch: opened %s on %s", describe(ts), w.label)
		} else {
			log.Printf("rcode watch: not opened: %s", describe(ts))
		}
		time.Sleep(2 * time.Second)
	}
}

// parseOpenEvent returns the targets of a program status report of rcode,
// from one line of "rex events --all --json". Everything in it comes from
// the host and is checked.
func parseOpenEvent(line []byte) ([]target, bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					CreatorName string `json:"creator_name"`
					Name        string `json:"name"`
					Payload     struct {
						Reason string `json:"reason"`
						Record struct {
							ID    string `json:"id"`
							State string `json:"state"`
							Kind  string `json:"kind"`
							App   string `json:"app"`
							Msg   string `json:"msg"`
						} `json:"record"`
					} `json:"payload"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if len(line) > 16*1024 || json.Unmarshal(line, &ev) != nil {
		return nil, false
	}
	be := ev.Payload.Event.Payload
	rec := be.Payload.Record
	if ev.Type != "session_event" || ev.Payload.Event.Type != "block_event" ||
		be.CreatorName != "com.superlogical.terminal" || be.Name != "program_status_changed" ||
		be.Payload.Reason != "report" || rec.App != statusApp || rec.State != "blocked" ||
		rec.Kind != "permission" || !strings.HasPrefix(rec.ID, statusApp+"/") ||
		!strings.HasPrefix(rec.Msg, statusPrefix) || len(rec.Msg) > statusMaxMsg {
		return nil, false
	}
	fields := strings.Split(strings.TrimPrefix(rec.Msg, statusPrefix), " ")
	if len(fields) == 0 || len(fields) > maxTargets {
		return nil, false
	}
	var ts []target
	for _, f := range fields {
		t := target{Path: f}
		if i := strings.LastIndex(f, ":"); i >= 0 {
			if !lineRE.MatchString(f[i+1:]) {
				return nil, false
			}
			t.Path = f[:i]
			t.Line, _ = strconv.Atoi(f[i+1:])
		}
		if checkTarget(t) != nil {
			return nil, false
		}
		ts = append(ts, t)
	}
	return ts, true
}

// confirm asks the user with a dialog of macOS. The label and the ssh
// host come from this Mac; the paths are checked (checkTarget), and go to
// osascript as arguments, not as script text.
func confirm(label string, host sshTarget, ts []target) (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, errors.New("the dialog needs macOS; use -dry-run elsewhere")
	}
	var paths []string
	for _, t := range ts {
		p := t.Path
		if t.Line > 0 {
			p += ":" + strconv.Itoa(t.Line)
		}
		paths = append(paths, p)
	}
	text := fmt.Sprintf("A program in a Rex pane of %s asks to open this in VS Code:\n\n%s\n\nVS Code connects with ssh to %s.",
		label, strings.Join(paths, "\n"), host)
	const script = `on run argv
	activate
	set r to display dialog (item 1 of argv) with title "rcode" buttons {"Cancel", "Open"} default button "Cancel" cancel button "Cancel" giving up after 60 with icon caution
	if gave up of r then return "cancel"
	return button returned of r
end run`
	out, err := exec.Command("osascript", "-e", script, text).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return false, nil // Cancel, or the dialog was closed
		}
		return false, err
	}
	return strings.TrimSpace(string(out)) == "Open", nil
}

// cmdPlist prints a launchd agent that runs "rcode watch" at login.
func cmdPlist(args []string) error {
	fs := flag.NewFlagSet("plist", flag.ContinueOnError)
	server := fs.String("server", "", "the label of the Rex host (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || !hostRE.MatchString(*server) {
		return errors.New("usage: rcode plist -server LABEL")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	fmt.Printf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>com.tomhjp.rcode.watch.%[1]s</string>
	<key>ProgramArguments</key>
	<array><string>%[2]s</string><string>watch</string><string>-server</string><string>%[1]s</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardOutPath</key><string>%[3]s/Library/Logs/rcode-watch.log</string>
	<key>StandardErrorPath</key><string>%[3]s/Library/Logs/rcode-watch.log</string>
</dict>
</plist>
`, *server, xmlEscape(self), xmlEscape(home))
	return nil
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
