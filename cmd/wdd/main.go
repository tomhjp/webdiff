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
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tomhjp/webdiff/internal/loopback"
	"github.com/tomhjp/webdiff/internal/tsauth"
	"github.com/tomhjp/webdiff/internal/wdd"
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

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sandbox := fs.String("sandbox", "", "base URL of the sandbox service, for example http://100.91.196.156:9419")
	dataDir := fs.String("data", defaultDataDir(), "directory of the git mirrors and the state of the user")
	gitConfig := fs.String("git-config", "", "git config file that replaces the global git config for wdd; its core.pager (delta) makes the look of the diffs")
	port := fs.String("port", "", "port of the hub service on the Tailscale IPs of this node, with HTTPS from tailscale cert; needs -clients and -sandbox-node")
	clients := fs.String("clients", "", "comma-separated stable node IDs of the client devices that can use the hub service")
	sandboxNode := fs.String("sandbox-node", "", "stable node ID of the sandbox; wdd refuses it as a client")
	devListen := fs.String("dev-listen", "", "loopback address (for example 127.0.0.1:9420) of a hub service with no TLS and no identity check, for development")
	fs.Parse(args)

	s, err := wdd.New(wdd.Config{
		Sandbox:   *sandbox,
		DataDir:   *dataDir,
		GitConfig: *gitConfig,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.Run(ctx)

	mux := http.NewServeMux()
	mux.Handle(s.Handler())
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
			if st.Self.ID == n {
				return errors.New("wdd must not run on the sandbox node")
			}
		}
		h := (&tsauth.Allowlist{
			WhoIs: lc,
			Allow: allow,
			Name:  "hub service",
		}).Middleware(mux)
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
			Handler:           loopback.Handler(mux),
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
	return nil
}
