// Package web is the web UI of wdd: the pages of webdiff for a browser,
// made by wdd from the view models of the hub service.
//
// The pages come from wdd, which is trusted, and not from the sandbox
// (docs/split/README.md). They use only the methods of the hub service,
// as a native client does: the Go code of this package calls them to
// make the pages, and app.js calls them with the Connect protocol for
// the actions and the streams. Thus the web UI cannot do more than a
// native client.
//
// Text from the sandbox is still in the view models: file names, commit
// messages, terminal output, branch names. This package writes it only
// as escaped HTML text, or as attribute values that it escaped, and
// app.js writes it only with textContent. The URLs of the links are made
// from parts that wdd checked.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1/hubv1alpha1connect"
	"tailscale.com/safeweb"
)

//go:embed assets/*.js assets/*.css assets/*.svg assets/*.tmpl
var assets embed.FS

func asset(name string) string {
	b, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

var (
	appJS      = asset("app.js")
	styleCSS   = asset("style.css")
	iconSprite = asset("icons.svg")
	favicons   = map[string]string{
		"/favicon.svg":          asset("favicon.svg"),
		"/favicon-progress.svg": asset("favicon-progress.svg"),
		"/favicon-complete.svg": asset("favicon-complete.svg"),
	}
	pageTmpl = template.Must(template.New("page").Parse(asset("page.html.tmpl")))
	xterm256 = computeXterm256CSS()
)

// Config is the configuration of the web UI.
type Config struct {
	// Hub is the hub service.
	Hub hubv1alpha1connect.HubServiceHandler
	// PaletteCSS is the CSS of the terminal palette of the user (see
	// webdiff palette). It comes from the workstation, not from the
	// sandbox.
	PaletteCSS string
}

// Server serves the pages.
type Server struct {
	hub     hubv1alpha1connect.HubServiceHandler
	palette string
}

// New returns a server of the pages.
func New(cfg Config) *Server {
	return &Server{
		hub:     cfg.Hub,
		palette: cfg.PaletteCSS,
	}
}

// Handler returns the handler of one listener: the pages, and the hub
// service at hubPath. secure is true for an HTTPS listener.
//
// safeweb adds the Content-Security-Policy and the other headers of the
// pages. The hub service is on the API mux of safeweb. A Connect call
// needs a JSON or proto content type, so a page of another site cannot
// send one without a CORS preflight, which wdd does not answer. As a
// second defense, the hub service and the GET routes that make a change
// refuse a request that a browser marks as from another site.
func Handler(s *Server, hubPath string, hub http.Handler, secure bool) (http.Handler, error) {
	browser := http.NewServeMux()
	s.register(browser)
	api := http.NewServeMux()
	api.Handle(hubPath, sameOrigin(hub))
	srv, err := safeweb.NewServer(safeweb.Config{
		SecureContext: secure,
		BrowserMux:    browser,
		APIMux:        api,
		CSP:           safeweb.DefaultCSP(),
		// The page has its CSS in <style> elements, and the diff and
		// terminal lines have 24-bit colors in style attributes.
		CSPAllowInlineStyles: true,
	})
	if err != nil {
		return nil, err
	}
	return gzipPages(srv), nil
}

func (s *Server) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /repos/{name}/", s.diff)
	mux.HandleFunc("GET /worktrees/{name}/", s.diff)
	mux.HandleFunc("GET /stream/{kind}/{name}/", s.stream)
	mux.HandleFunc("GET /pane", s.pane)
	mux.Handle("GET /agent/{kind}/{name}/", sameOrigin(http.HandlerFunc(s.startAgent)))
	mux.HandleFunc("GET /file/{kind}/{name}/{path...}", s.file)
	mux.HandleFunc("GET /history/{$}", s.historyList)
	mux.HandleFunc("GET /history/{id}", s.historyEntry)
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(appJS))
	})
	for path, svg := range favicons {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("Cache-Control", "public, max-age=300")
			w.Write([]byte(svg))
		})
	}
}

// sameOrigin refuses a request that a browser marks as from another
// site or from another origin of the same site. A request with no
// Sec-Fetch-Site header is from a client that is not a browser, or from
// an old browser; Connect calls from those still need a JSON or proto
// content type.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "cross-site request", http.StatusForbidden)
		}
	})
}

// gzipPages compresses the pages. A diff page can be several MB of
// HTML. The hub service is not compressed here: Connect compresses its
// messages itself, and the streams must not wait in a buffer.
func gzipPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		next.ServeHTTP(&gzipWriter{
			ResponseWriter: w,
			gz:             gz,
		}, r)
	})
}

type gzipWriter struct {
	http.ResponseWriter
	gz *gzip.Writer
}

func (w *gzipWriter) Write(b []byte) (int, error) { return w.gz.Write(b) }

// page writes a page with body. agent is the agent that the copy of the
// page names.
func (s *Server) page(w http.ResponseWriter, body string, agent string) {
	var buf bytes.Buffer
	err := pageTmpl.Execute(&buf, struct {
		StyleCSS    template.CSS
		Xterm256CSS template.CSS
		PaletteCSS  template.CSS
		IconSprite  template.HTML
		Body        template.HTML
		AgentName   string
	}{
		StyleCSS:    template.CSS(styleCSS),
		Xterm256CSS: template.CSS(xterm256),
		PaletteCSS:  template.CSS(s.palette),
		IconSprite:  template.HTML(iconSprite),
		Body:        template.HTML(body),
		AgentName:   agent,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}

// fail writes the error of a call of the hub service.
func fail(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		status = http.StatusNotFound
	case connect.CodeInvalidArgument:
		status = http.StatusBadRequest
	case connect.CodeUnimplemented:
		status = http.StatusNotImplemented
	}
	var ce *connect.Error
	msg := err.Error()
	if errors.As(err, &ce) {
		msg = ce.Message()
	}
	http.Error(w, msg, status)
}

// call calls a method of the hub service.
func call[Req, Resp any](ctx context.Context, f func(context.Context, *connect.Request[Req]) (*connect.Response[Resp], error), req *Req) (*Resp, error) {
	resp, err := f(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// checkoutRef returns the checkout of the URL segments kind ("repos" or
// "worktrees") and name. The hub service checks the name.
func checkoutRef(kind, name string) (*hubv1.CheckoutRef, bool) {
	var k hubv1.CheckoutKind
	switch kind {
	case "repos":
		k = hubv1.CheckoutKind_CHECKOUT_KIND_REPO
	case "worktrees":
		k = hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	default:
		return nil, false
	}
	if name == "" || strings.ContainsAny(name, "/?#") {
		return nil, false
	}
	return &hubv1.CheckoutRef{
		Kind: k,
		Name: name,
	}, true
}

// kindSegment is the URL segment of the kind of ref.
func kindSegment(ref *hubv1.CheckoutRef) string {
	if ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		return "worktrees"
	}
	return "repos"
}

// refURL is the URL of the diff page of ref, for example
// "/worktrees/webdiff-split/".
func refURL(ref *hubv1.CheckoutRef) string {
	return "/" + kindSegment(ref) + "/" + url.PathEscape(ref.GetName()) + "/"
}

// fileURL is the URL of the file view of p in ref.
func fileURL(ref *hubv1.CheckoutRef, p string) string {
	u := "/file/" + kindSegment(ref) + "/" + url.PathEscape(ref.GetName()) + "/"
	var segs []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			segs = append(segs, url.PathEscape(seg))
		}
	}
	return u + strings.Join(segs, "/")
}

// sessionQuery returns the query that selects session n and agent, or
// "". Session 1 and no agent need no parameter.
func sessionQuery(n int32, agent string) string {
	v := url.Values{}
	if n > 1 {
		v.Set("n", strconv.Itoa(int(n)))
	}
	if agent != "" {
		v.Set("agent", agent)
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// sessionNumber reads ?n=. It is 1 if not set, and false if bad.
func sessionNumber(q url.Values) (int32, bool) {
	v := q.Get("n")
	if v == "" {
		return 1, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 99 {
		return 0, false
	}
	return int32(n), true
}

// formatLastUsed is the time since t, in short form: "now", "5m", "3h",
// "2d". It is "" for no time.
func formatLastUsed(t time.Time, now time.Time) string {
	if t.IsZero() || t.Unix() <= 0 {
		return ""
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// hb builds HTML. All text goes through text or f, which escape it.
type hb struct {
	strings.Builder
}

// safe is HTML that the code of this package made. f does not escape
// it.
type safe string

// raw writes markup of this package.
func (b *hb) raw(s safe) { b.WriteString(string(s)) }

// text writes escaped text.
func (b *hb) text(s string) { b.WriteString(html.EscapeString(s)) }

// f writes format with the args. It escapes each argument that is not
// safe or a number, so that a value can go in text and in a quoted
// attribute.
func (b *hb) f(format safe, args ...any) {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case safe:
			out[i] = string(v)
		case int, int32, int64, uint32, bool:
			out[i] = v
		case string:
			out[i] = html.EscapeString(v)
		default:
			out[i] = html.EscapeString(fmt.Sprint(v))
		}
	}
	fmt.Fprintf(b, string(format), out...)
}

// computeXterm256CSS returns the rules of the classes .term-fgxN and
// .term-bgxN of the 256-color palette. 0 to 15 are the colors of the
// palette of style.css and palette.css.
func computeXterm256CSS() string {
	colors := make([]string, 256)
	for i := 0; i < 16; i++ {
		colors[i] = fmt.Sprintf("var(--color-%d)", i)
	}
	for i := 16; i < 232; i++ {
		idx := i - 16
		colors[i] = fmt.Sprintf("rgb(%d,%d,%d)", (idx/36)*51, ((idx%36)/6)*51, (idx%6)*51)
	}
	for i := 232; i < 256; i++ {
		v := 8 + (i-232)*10
		colors[i] = fmt.Sprintf("rgb(%d,%d,%d)", v, v, v)
	}
	var b strings.Builder
	for i, c := range colors {
		fmt.Fprintf(&b, ".term-fgx%d{color:%s}.term-bgx%d{background:%s}\n", i, c, i, c)
	}
	return b.String()
}

func strconvI(n int32) string { return strconv.Itoa(int(n)) }

// repoRE is the form of a GitHub repo, "owner/name".
var repoRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func repoPattern(s string) bool { return repoRE.MatchString(s) }

func logf(format string, args ...any) {
	log.Printf("web: "+format, args...)
}
