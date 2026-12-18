// wdd is the trusted server of the split (see docs/split/README.md).
// It runs on a workstation of the user, gets facts from the sandbox
// service, and serves the hub service to the clients.
//
// Usage:
//
//	wdd serve -sandbox <url> [flags]
//	wdd ctl -hub <url> <command> [args]
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tomhjp/webdiff/internal/loopback"
	"github.com/tomhjp/webdiff/internal/prs"
	"github.com/tomhjp/webdiff/internal/tsauth"
	"github.com/tomhjp/webdiff/internal/wdd"
	"github.com/tomhjp/webdiff/internal/wdd/web"
	"tailscale.com/client/local"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("wdd: ")
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "ctl":
		err = ctl(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wdd:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  wdd serve -sandbox <url> [flags]   serve the hub service
  wdd ctl -hub <url> <command>       call the hub service (see wdd ctl -h)
`)
	os.Exit(2)
}

func defaultDataDir() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "wdd")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "wdd")
}

// defaultPalettePath is the palette file of webdiff,
// ~/.config/webdiff/palette.css.
func defaultPalettePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "webdiff", "palette.css")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sandbox := fs.String("sandbox", "", "base URL of the sandbox service, for example http://100.91.196.156:9419")
	dataDir := fs.String("data", defaultDataDir(), "directory of the git mirrors and the state of the user")
	gitConfig := fs.String("git-config", "", "git config file that replaces the global git config for wdd; its core.pager (delta) makes the look of the diffs")
	port := fs.String("port", "", "port of the hub service on the Tailscale IPs of this node, with HTTPS from tailscale cert; needs -clients and -sandbox-node")
	clients := fs.String("clients", "", "comma-separated stable node IDs of the client devices that can use the hub service")
	sandboxNode := fs.String("sandbox-node", "", "stable node ID of the sandbox; wdd refuses it as a client")
	sameNode := fs.Bool("insecure-same-node", false, "let wdd run on the sandbox node itself, for tests before there is a workstation; the sandbox can then read and change the state of wdd (docs/split/README.md, S10)")
	redirectPort := fs.String("http-redirect-port", "", "port (for example 80) on the Tailscale IPs of this node that redirects plain HTTP to the HTTPS of -port, for the same clients; empty turns it off")
	devListen := fs.String("dev-listen", "", "loopback address (for example 127.0.0.1:9420) of a hub service with no TLS and no identity check, for development")
	maintner := fs.String("maintner", "", "base URL of a maintner server (for example http://maintner.corp.ts.net) that supplies the GitHub pull request of each branch")
	prPoll := fs.Duration("pr-poll", 15*time.Minute, "interval of the git ls-remote poll for the pull requests of repos that maintner does not watch, or of all repos with no -maintner, while a branch of the repo has a commit from the last 3 hours; 0 turns the poll off")
	prPollIdle := fs.Duration("pr-poll-idle", 24*time.Hour, "interval of the git ls-remote poll for a repo with no commit on its branches in the last 3 hours")
	gitProxy := fs.String("git-proxy", "", "base URL of a read-only git proxy (for example git://rogitproxy.corp.ts.net) that the pull request poll uses for private repos; it tries public GitHub first")
	importIssues := fs.String("import-branch-issues", "", "branch-issues.json of the webdiff of before the split; wdd copies it if it has no branch issues")
	palette := fs.String("palette", defaultPalettePath(), "CSS file of the terminal palette of the web UI (webdiff palette makes it); a missing file is no palette")
	fs.Parse(args)

	s, err := wdd.New(wdd.Config{
		Sandbox:   *sandbox,
		DataDir:   *dataDir,
		GitConfig: *gitConfig,
		PRs: prs.Config{
			Maintner:    *maintner,
			GitPoll:     *prPoll,
			GitPollIdle: *prPollIdle,
			GitProxy:    *gitProxy,
		},
		ImportBranchIssues: *importIssues,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		s.Run(ctx)
	}()

	// Each listener serves the web UI and the hub service. The web
	// UI uses only the hub service, as a native client does.
	paletteCSS, err := os.ReadFile(*palette)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("-palette: %w", err)
	}
	ui := web.New(web.Config{
		Hub:        s,
		PaletteCSS: string(paletteCSS),
	})
	hubPath, hubHandler := s.Handler()
	tlsHandler, err := web.Handler(ui, hubPath, hubHandler, true)
	if err != nil {
		return err
	}
	devHandler, err := web.Handler(ui, hubPath, hubHandler, false)
	if err != nil {
		return err
	}
	errCh := make(chan error, 8)
	var servers []*http.Server

	if *port != "" {
		allow, err := tsauth.ParseNodes(*clients)
		if err != nil {
			return fmt.Errorf("-clients: %w", err)
		}
		deny, err := tsauth.ParseNodes(*sandboxNode)
		if err != nil {
			return fmt.Errorf("-sandbox-node: %w", err)
		}
		if len(deny) == 0 {
			return errors.New("-port needs -sandbox-node, so that wdd can refuse the sandbox")
		}
		if err := tsauth.Check(allow, deny); err != nil {
			return fmt.Errorf("-clients: %w", err)
		}
		lc := &local.Client{}
		st, err := lc.StatusWithoutPeers(ctx)
		if err != nil {
			return fmt.Errorf("tailscale status: %w", err)
		}
		if st.Self == nil || len(st.Self.TailscaleIPs) == 0 {
			return errors.New("this node has no Tailscale IPs")
		}
		for _, n := range deny {
			if st.Self.ID == n && !*sameNode {
				return errors.New("wdd must not run on the sandbox node (see -insecure-same-node)")
			}
		}
		if *sameNode {
			log.Printf("-insecure-same-node: wdd runs with no protection from the sandbox")
		}
		h := (&tsauth.Allowlist{
			WhoIs: lc,
			Allow: allow,
			Name:  "hub service",
		}).Middleware(tlsHandler)
		for _, ip := range st.Self.TailscaleIPs {
			addr := net.JoinHostPort(ip.String(), *port)
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			srv := &http.Server{
				Handler:           h,
				ReadHeaderTimeout: 10 * time.Second,
				TLSConfig: &tls.Config{
					GetCertificate: lc.GetCertificate,
				},
			}
			servers = append(servers, srv)
			log.Printf("hub service on https://%s", addr)
			go func() { errCh <- srv.ServeTLS(ln, "", "") }()
		}
		if *redirectPort != "" {
			// The certificate of tailscale cert has only the
			// MagicDNS name, so the redirect goes to that name.
			host := strings.TrimSuffix(st.Self.DNSName, ".")
			if host == "" {
				return errors.New("-http-redirect-port: this node has no MagicDNS name")
			}
			if *port != "443" {
				host = net.JoinHostPort(host, *port)
			}
			rh := (&tsauth.Allowlist{
				WhoIs: lc,
				Allow: allow,
				Name:  "HTTP redirect",
			}).Middleware(httpsRedirect(host))
			for _, ip := range st.Self.TailscaleIPs {
				addr := net.JoinHostPort(ip.String(), *redirectPort)
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					return err
				}
				srv := &http.Server{
					Handler:           rh,
					ReadHeaderTimeout: 10 * time.Second,
				}
				servers = append(servers, srv)
				log.Printf("redirect from http://%s to https://%s", addr, host)
				go func() { errCh <- srv.Serve(ln) }()
			}
		}
	} else if *redirectPort != "" {
		return errors.New("-http-redirect-port needs -port")
	}
	if *devListen != "" {
		if err := loopback.CheckAddr(*devListen); err != nil {
			return fmt.Errorf("-dev-listen: %w", err)
		}
		ln, err := net.Listen("tcp", *devListen)
		if err != nil {
			return err
		}
		srv := &http.Server{
			// Only requests with a loopback Host (see package
			// loopback).
			Handler:           loopback.Handler(devHandler),
			ReadHeaderTimeout: 10 * time.Second,
		}
		servers = append(servers, srv)
		log.Printf("hub service on http://%s (development, no identity check)", ln.Addr())
		go func() { errCh <- srv.Serve(ln) }()
	}
	if len(servers) == 0 {
		return errors.New("set -port or -dev-listen")
	}
	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}
	for _, srv := range servers {
		srv.Close()
	}
	stop()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
	}
	return nil
}

// httpsRedirect redirects each request to the same path and query on
// https://host. It is not a permanent redirect: wdd can move to another
// node (milestone 2 of docs/split/README.md).
func httpsRedirect(host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := url.URL{
			Scheme:   "https",
			Host:     host,
			Path:     r.URL.Path,
			RawQuery: r.URL.RawQuery,
		}
		http.Redirect(w, r, u.String(), http.StatusFound)
	})
}
