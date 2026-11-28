package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tailscale.com/client/local"
)

// workstationsURL is the JSON listing of corp VMs. The shape matches
// tailscale.io/misc/vmwrangler.VM; we decode only the fields we need.
const workstationsURL = "https://workstations.corp.ts.net/json"

// clientHeader is the request header that the desktop client adds to
// each request that it sends to the sandbox. Its value is the base URL
// of the actions server of the client, for example
// "http://webdiff:8081". When it is there, the sandbox shows the
// controls that only the desktop client can do, for example "send to
// github", as links to the actions server. It is not a security
// control: the sandbox is not trusted, and the actions server makes its
// own checks.
const clientHeader = "X-Webdiff-Client"

// githubReposUsage is the usage of the -github-repos flag.
const githubReposUsage = "comma-separated GitHub repos that webdiff can push to and fetch from, as owner/name or owner/*, in addition to the repos in -repos-dir; the sandbox names the repo of a checkout, so webdiff refuses all other repos"

// runClient is the desktop mode. It is a reverse proxy in front of a
// remote webdiff sandbox, so the browser talks to the desktop.
//
// The sandbox is not trusted (see docs/security.md), and the pages
// that the proxy shows come from the sandbox. Thus the proxy has no
// endpoints that do actions. The actions that use the credentials of
// the desktop, for example a push to GitHub, are on a second listener,
// the actions server, on a different port and so a different origin.
// The pages of the sandbox can only link to it. The actions server
// makes its own pages, and each action needs a click on such a page.
//
// By default it listens on 127.0.0.1:8080, and the actions server on
// 127.0.0.1:8081. Both accept only the host name in -hostname
// ("webdiff"), from an /etc/hosts entry such as "127.0.0.1 webdiff".
// The browser treats http://localhost and http://127.0.0.1 as secure
// contexts, where a page can install a service worker that stays and
// controls later pages of that origin. http://webdiff:8081 is not a
// secure context, so content from the sandbox can never install a
// service worker on the origin of the actions server.
func runClient(args []string) error {
	fs := flag.NewFlagSet("client", flag.ContinueOnError)
	listenFlag := fs.String("listen", "127.0.0.1:8080", "comma-separated addresses to listen on; use loopback or Tailscale IPs, never a wildcard address")
	actionsPortFlag := fs.Int("actions-port", 0, "port of the actions server, on the same IPs as -listen; defaults to the port of each -listen address plus 1")
	hostnameFlag := fs.String("hostname", "webdiff", "the only host name that the client accepts, from an /etc/hosts entry such as \"127.0.0.1 webdiff\"; not localhost or an IP address of loopback")
	githubURLFlag := fs.String("github-url", "git@github.com:{repo}.git", "URL to push to; {repo} is replaced with owner/name of the GitHub repo")
	reposFlag := fs.String("github-repos", "", githubReposUsage)
	reposDirFlag := fs.String("repos-dir", defaultReposDir(), reposDirUsage)
	sshHostFlag := fs.String("ssh-host", "", "how this device reaches the sandbox with ssh (an ~/.ssh/config alias), for the Zed, VS Code, and Ghostty links; defaults to the host of the sandbox")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: webdiff client [flags] [<sandbox-host[:port]>]")
		fmt.Fprintln(fs.Output(), "  with no host, finds the LLM sandbox VM of the user")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	repos, err := parseRepoAllowlist(*reposFlag)
	if err != nil {
		return err
	}
	rest := fs.Args()
	var endpoint string
	switch len(rest) {
	case 0:
		fmt.Println("looking up LLM sandbox VM...")
		name, err := discoverSandbox(context.Background())
		if err != nil {
			return fmt.Errorf("auto-discover sandbox: %w (try: webdiff client <host>)", err)
		}
		fmt.Printf("discovered sandbox: %s\n", name)
		endpoint = name
	case 1:
		endpoint = rest[0]
	default:
		fs.Usage()
		return errors.New("at most one sandbox endpoint argument allowed")
	}
	upstream, err := parseSandboxURL(endpoint)
	if err != nil {
		return fmt.Errorf("parse sandbox endpoint: %w", err)
	}
	sshHost := strings.TrimSpace(*sshHostFlag)
	if sshHost == "" {
		sshHost = upstream.Hostname()
	}
	if !validSSHHost(sshHost) {
		return fmt.Errorf("bad -ssh-host %q", sshHost)
	}

	hostname := strings.ToLower(strings.TrimSpace(*hostnameFlag))
	if err := checkClientHostname(hostname); err != nil {
		return err
	}
	var addrs []string
	for _, a := range strings.Split(*listenFlag, ",") {
		if a = strings.TrimSpace(a); a != "" {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return errors.New("no addresses to listen on")
	}
	listenIPs, err := resolveListenIPs(addrs)
	if err != nil {
		return err
	}
	// Connections to a Tailscale IP of this device come from that IP,
	// not from loopback, so clientGuard needs the Tailscale IPs.
	var selfIPs []netip.Addr
	if slices.ContainsFunc(listenIPs, func(ip netip.Addr) bool { return !ip.IsLoopback() }) {
		if selfIPs, err = tailscaleIPs(context.Background()); err != nil {
			return fmt.Errorf("find the Tailscale IPs of this device: %w", err)
		}
	}
	// actionsPorts maps the port of each proxy address to the port of
	// its actions server.
	actionsPorts := map[string]string{}
	var actionsAddrs []string
	for _, a := range addrs {
		host, port, err := net.SplitHostPort(a)
		if err != nil {
			return fmt.Errorf("bad -listen address %q: %w", a, err)
		}
		if err := checkNotWildcard(host); err != nil {
			return fmt.Errorf("-listen %s: %w", a, err)
		}
		ap := *actionsPortFlag
		if ap == 0 {
			p, err := strconv.Atoi(port)
			if err != nil || p == 0 {
				return fmt.Errorf("bad port in -listen address %q", a)
			}
			ap = p + 1
		}
		actionsPorts[port] = strconv.Itoa(ap)
		actionsAddrs = append(actionsAddrs, net.JoinHostPort(host, strconv.Itoa(ap)))
	}

	sender := &githubSender{
		upstream:  upstream,
		urlFormat: *githubURLFlag,
		cacheDir:  defaultSendCacheDir(),
		repos:     repos,
		reposDir:  *reposDirFlag,
	}
	actions, err := newActionsServer(sender, upstream, sshHost)
	if err != nil {
		return err
	}

	proxy := &httputil.ReverseProxy{
		// SSE and chunked responses flush on their own, but -1 also
		// covers an endpoint that streams with another Content-Type.
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)
			// Keep the Host of the browser, so that it agrees with
			// the Origin header for the CSRF checks of the sandbox.
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del(clientHeader)
			if base := actionsBase(pr.In, hostname, actionsPorts); base != "" {
				pr.Out.Header.Set(clientHeader, base)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("proxy %s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "upstream unreachable: "+err.Error(), http.StatusBadGateway)
		},
	}

	proxySrv := &http.Server{
		Handler: &clientGuard{
			hostname: hostname,
			selfIPs:  selfIPs,
			next:     proxy,
		},
		ReadHeaderTimeout: 10 * time.Second,
		// No ReadTimeout or WriteTimeout: they would stop SSE and
		// WebSocket connections.
	}
	actionsSrv := &http.Server{
		Handler: &clientGuard{
			hostname: hostname,
			selfIPs:  selfIPs,
			next:     actions.handler(),
		},
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, len(addrs)+len(actionsAddrs))
	serve := func(srv *http.Server, addr string) error {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			// Do not share a port with another program: on loopback
			// it can be a port that VS Code forwards from the sandbox.
			return fmt.Errorf("listen %s (is another program on this port?): %w", addr, err)
		}
		go func() { errCh <- srv.Serve(ln) }()
		return nil
	}
	for _, addr := range addrs {
		if err := serve(proxySrv, addr); err != nil {
			return err
		}
	}
	for _, addr := range actionsAddrs {
		if err := serve(actionsSrv, addr); err != nil {
			return err
		}
	}
	fmt.Printf("webdiff client on %s → %s\n", strings.Join(addrs, ", "), upstream)
	fmt.Printf("actions server on %s\n", strings.Join(actionsAddrs, ", "))
	if allowed := sender.allowlist(); len(allowed) == 0 {
		fmt.Println("no GitHub repos are allowed: send to github is off; clone your repos into -repos-dir, or set -github-repos")
	} else {
		fmt.Printf("allowed GitHub repos: %s\n", strings.Join(allowed, ", "))
	}
	if !hostnameResolvesTo(hostname, listenIPs) {
		fmt.Printf("warning: %s does not resolve to %s; add this line to /etc/hosts:\n  %s %s\n", hostname, listenIPs[0], listenIPs[0], hostname)
	}
	_, port, _ := net.SplitHostPort(addrs[0])
	fmt.Printf("Open %s in your browser\n", clientURL(hostname, port))
	return <-errCh
}

// clientURL returns the URL of the client on port.
func clientURL(hostname, port string) string {
	if port == "80" {
		return "http://" + hostname + "/"
	}
	return "http://" + net.JoinHostPort(hostname, port) + "/"
}

// checkClientHostname returns an error if the browser can treat
// hostname as a secure context, or if it is not a plain host name. In
// a secure context, sandbox content in the proxy could install a
// service worker, which stays in the browser and controls the later
// pages of the origin. For the proxy, the sandbox controls the content
// anyway, but the origin can be the origin of other local programs. For
// the actions server, a service worker could read the token. The
// browser decides from the host in the URL, not from the address that
// the name resolves to, so a name from /etc/hosts that maps to
// 127.0.0.1 is not a secure context.
func checkClientHostname(hostname string) error {
	h := strings.TrimSuffix(hostname, ".")
	if ip, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		if ip.IsLoopback() {
			return fmt.Errorf("-hostname %s is a loopback address, which browsers treat as a secure context; use a name from /etc/hosts, for example \"127.0.0.1 webdiff\"", hostname)
		}
		return nil
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return fmt.Errorf("-hostname %s is a localhost name, which browsers treat as a secure context; use a name from /etc/hosts, for example \"127.0.0.1 webdiff\"", hostname)
	}
	if !regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`).MatchString(h) {
		return fmt.Errorf("bad -hostname %q", hostname)
	}
	return nil
}

// resolveListenIPs returns the IPs of the hosts of addrs. It returns an
// error for a wildcard address.
func resolveListenIPs(addrs []string) ([]netip.Addr, error) {
	var ips []netip.Addr
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			return nil, fmt.Errorf("bad -listen address %q: %w", a, err)
		}
		if err := checkNotWildcard(host); err != nil {
			return nil, fmt.Errorf("-listen %s: %w", a, err)
		}
		names, err := net.LookupHost(host)
		if err != nil {
			return nil, fmt.Errorf("-listen %s: %w", a, err)
		}
		for _, n := range names {
			if ip, err := netip.ParseAddr(n); err == nil {
				if ip.IsUnspecified() {
					return nil, fmt.Errorf("-listen %s: wildcard address", a)
				}
				ips = append(ips, ip.Unmap())
			}
		}
	}
	if len(ips) == 0 {
		return nil, errors.New("no addresses to listen on")
	}
	return ips, nil
}

// hostnameResolvesTo reports whether hostname resolves to one of ips.
func hostnameResolvesTo(hostname string, ips []netip.Addr) bool {
	names, err := net.LookupHost(hostname)
	if err != nil {
		return false
	}
	for _, n := range names {
		if ip, err := netip.ParseAddr(n); err == nil && slices.Contains(ips, ip.Unmap()) {
			return true
		}
	}
	return false
}

// actionsBase returns the base URL of the actions server for the
// request r to the proxy, or "" if it cannot tell.
func actionsBase(r *http.Request, hostname string, actionsPorts map[string]string) string {
	la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return ""
	}
	_, port, err := net.SplitHostPort(la.String())
	if err != nil {
		return ""
	}
	ap, ok := actionsPorts[port]
	if !ok {
		return ""
	}
	return "http://" + net.JoinHostPort(hostname, ap)
}

// checkNotWildcard returns an error if host is a wildcard address. The
// client acts with the credentials of this device, so it must not
// listen on all interfaces.
func checkNotWildcard(host string) error {
	if host == "" {
		return errors.New("no host: that is the wildcard address")
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && ip.IsUnspecified() {
		return errors.New("wildcard address; use a Tailscale IP or a loopback address")
	}
	return nil
}

// tailscaleIPs returns the Tailscale IPs of this device, from the
// local tailscaled.
func tailscaleIPs(ctx context.Context) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var lc local.Client
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		return nil, err
	}
	if st.Self == nil || len(st.Self.TailscaleIPs) == 0 {
		return nil, errors.New("tailscale status has no IPs")
	}
	return st.Self.TailscaleIPs, nil
}

// clientGuard accepts only requests that come from this device. The
// client can listen on the Tailscale IPs, so other devices of the
// tailnet can connect to it, but the client acts with the credentials
// of this device and the identity of its user.
//
// It also accepts only the host name of the client. This stops DNS
// rebinding, and it keeps the client off origins that the browser
// treats as secure contexts (see checkClientHostname). The actions
// server makes its own checks against cross-site requests (see
// actionsServer).
type clientGuard struct {
	hostname string
	selfIPs  []netip.Addr
	next     http.Handler
}

func (g *clientGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.fromSelf(r.RemoteAddr) {
		log.Printf("client: denied %s %s from %s: not this device", r.Method, r.URL.Path, r.RemoteAddr)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	host, port := r.Host, ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}
	if strings.TrimSuffix(strings.ToLower(host), ".") != g.hostname {
		if port == "" {
			port = "80"
		}
		http.Error(w, fmt.Sprintf("this webdiff client accepts only the host name %s: open %s (add \"127.0.0.1 %s\" to /etc/hosts)", g.hostname, clientURL(g.hostname, port), g.hostname), http.StatusMisdirectedRequest)
		return
	}
	g.next.ServeHTTP(w, r)
}

// fromSelf reports whether remoteAddr is an address of this device: a
// loopback address or one of its Tailscale IPs.
func (g *clientGuard) fromSelf(remoteAddr string) bool {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, self := range g.selfIPs {
		if ip == self {
			return true
		}
	}
	return false
}

// parseSandboxURL accepts host, host:port, [ipv6]:port, or http://...
// and returns a URL of the sandbox. With no port, it uses port 80.
// It does not accept https://, because the sandbox serves plain HTTP
// on Tailscale.
func parseSandboxURL(s string) (*url.URL, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty endpoint")
	}
	if strings.HasPrefix(s, "https://") {
		return nil, errors.New("https not supported (sandbox is plain HTTP on Tailscale)")
	}
	if !strings.HasPrefix(s, "http://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Hostname() == "" {
		return nil, errors.New("missing host")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u, nil
}

// discoverSandbox queries the corp workstations service for the
// caller's LLM sandbox VM, mirroring the lookup that misc/aif uses.
// Returns the VM's name (a Tailscale MagicDNS-resolvable hostname).
func discoverSandbox(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", workstationsURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetching %s: %w", workstationsURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetching %s: %s", workstationsURL, resp.Status)
	}
	// Minimal subset of vmwrangler.VM — we only read these fields.
	var vms []struct {
		Name       string
		State      string
		ClientTags map[string]string
	}
	if err := json.NewDecoder(resp.Body).Decode(&vms); err != nil {
		return "", fmt.Errorf("decoding response: %w", err)
	}
	var matches []string
	for _, vm := range vms {
		if vm.ClientTags["purpose"] == "llm-sandbox" && vm.State == "running" {
			matches = append(matches, vm.Name)
		}
	}
	switch len(matches) {
	case 0:
		return "", errors.New("no running LLM sandbox VM found")
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("multiple running LLM sandbox VMs found: %s", strings.Join(matches, ", "))
	}
}
