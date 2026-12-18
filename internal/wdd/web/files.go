package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
)

// The file view and the history pages, as in the webdiff of today.

// mdRenderer renders Markdown files. Raw HTML in the Markdown is left
// out, and links with dangerous schemes (javascript:, data:, ...) are
// dropped: these are the defaults of goldmark.
var mdRenderer = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

// rawTypes are the content types that the raw view keeps. The bytes
// come from the sandbox, and the page is on the origin of wdd, so the
// raw view never serves HTML, SVG, or script as such. All other files
// are text/plain or a download.
var rawTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
	"image/webp": true,
	"image/bmp":  true,
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	ref, ok := checkoutRef(r.PathValue("kind"), r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	sub := strings.Trim(r.PathValue("path"), "/")
	q := r.URL.Query()
	if q.Get("raw") == "1" {
		s.rawFile(w, r, ref, sub)
		return
	}
	resp, err := call(r.Context(), s.hub.GetFile, &hubv1.GetFileRequest{
		Ref:    ref,
		Path:   sub,
		Source: q.Get("view") == "source",
	})
	if err != nil {
		fail(w, err)
		return
	}
	fv := resp.GetFile()
	var b hb
	switch c := fv.GetContent().(type) {
	case *hubv1.FileView_Directory:
		writeFileHeading(&b, fv, headingOpts{})
		b.raw(`<div class="dir-list">`)
		if sub != "" {
			parent := path.Dir(sub)
			if parent == "." {
				parent = ""
			}
			b.f(`<a class="dir-row dir-folder" href="%s"><span class="dir-name">..</span></a>`, fileURL(ref, parent))
		}
		n := 0
		for _, e := range c.Directory.GetEntries() {
			if e.GetName() == ".git" {
				continue
			}
			n++
			cls := "dir-row"
			if e.GetIsDir() {
				cls += " dir-folder"
			}
			b.f(`<a class="%s" href="%s"><span class="dir-name">%s</span></a>`, cls, fileURL(ref, path.Join(sub, e.GetName())), e.GetName())
		}
		if n == 0 {
			b.raw(`<p class="empty">(empty directory)</p>`)
		}
		b.raw(`</div>`)
	case *hubv1.FileView_Text:
		mdView := ""
		if isMarkdown(sub) {
			mdView = "source"
		}
		writeFileHeading(&b, fv, headingOpts{
			raw:    true,
			mdView: mdView,
			fit:    true,
		})
		b.raw(`<div class="term-container"><div class="term-inner"><pre class="chroma"><code>`)
		for i, l := range c.Text.GetLines() {
			ln := i + 1
			b.f(`<span class="line" id="L%d"><span class="ln"><a class="lnlinks" href="#L%d">%d</a></span><span class="cl">`, ln, ln, ln)
			writeRuns(&b, l)
			b.raw("\n</span></span>")
		}
		b.raw(`</code></pre></div></div>`)
	case *hubv1.FileView_Markdown:
		writeFileHeading(&b, fv, headingOpts{
			raw:    true,
			mdView: "rendered",
		})
		var out bytes.Buffer
		if err := mdRenderer.Convert([]byte(c.Markdown.GetSource()), &out); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		b.raw(`<div class="md-body">`)
		// goldmark escapes the text and leaves out raw HTML.
		b.raw(safe(out.String()))
		b.raw(`</div>`)
	case *hubv1.FileView_Placeholder:
		writeFileHeading(&b, fv, headingOpts{
			raw: true,
		})
		b.f(`<p class="empty">%s</p>`, c.Placeholder)
	}
	s.page(w, b.String(), "")
}

func isMarkdown(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

// rawFile serves the bytes of a file. The bytes are from the sandbox,
// and the response is on the origin of wdd, so it is an image or text
// only, with a CSP sandbox that stops all script.
func (s *Server) rawFile(w http.ResponseWriter, r *http.Request, ref *hubv1.CheckoutRef, sub string) {
	resp, err := call(r.Context(), s.hub.GetRawFile, &hubv1.GetRawFileRequest{
		Ref:  ref,
		Path: sub,
	})
	if err != nil {
		fail(w, err)
		return
	}
	ct := resp.GetContentType()
	switch {
	case rawTypes[ct]:
	case strings.HasPrefix(ct, "text/"), ct == "application/json":
		ct = "text/plain; charset=utf-8"
	default:
		ct = "application/octet-stream"
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(sub)))
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(resp.GetContent())
}

type headingOpts struct {
	raw    bool
	mdView string
	fit    bool
}

// writeFileHeading writes the heading of the file view: a breadcrumb of
// the path, and the buttons.
func writeFileHeading(b *hb, fv *hubv1.FileView, opts headingOpts) {
	ref := fv.GetRef()
	sub := fv.GetPath()
	b.raw(`<div class="page-heading"><div class="page-heading-row page-heading-row-scroll crumb-row"><span class="branch">`)
	b.f(`<a class="crumb" href="%s">%s</a>`, fileURL(ref, ""), ref.GetName())
	cumulative := ""
	for _, seg := range strings.Split(sub, "/") {
		if seg == "" {
			continue
		}
		cumulative = path.Join(cumulative, seg)
		b.raw(`<span class="crumb-sep"> / </span>`)
		b.f(`<a class="crumb" href="%s">%s</a>`, fileURL(ref, cumulative), seg)
	}
	b.raw(`</span></div>`)
	b.raw(`<div class="page-heading-row page-heading-row-scroll"><div class="header-buttons">`)
	b.raw(`<a class="toggle" href="/">home</a>`)
	b.f(`<a class="toggle" href="%s">diff</a>`, refURL(ref))
	writeCopyButton(b, fv.GetDisplayPath(), "toggle")
	u := fileURL(ref, sub)
	if opts.raw {
		b.f(`<a class="toggle" href="%s?raw=1">raw</a>`, u)
	}
	switch opts.mdView {
	case "rendered":
		b.f(`<a class="toggle" href="%s?view=source">source</a>`, u)
	case "source":
		b.f(`<a class="toggle" href="%s">rendered</a>`, u)
	}
	if opts.fit {
		b.raw(`<button class="toggle" type="button" id="fit-width" title="scale text so the longest line fits the viewport">fit</button>`)
	}
	b.raw(`</div></div></div>`)
}

// historyList serves /history/, the archived sessions, the newest
// first. ?kind= and ?name= select the sessions of one checkout.
func (s *Server) historyList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := &hubv1.ListHistoryRequest{}
	ref, filtered := checkoutRef(q.Get("kind"), q.Get("name"))
	if filtered {
		req.Ref = ref
	}
	resp, err := call(r.Context(), s.hub.ListHistory, req)
	if err != nil {
		fail(w, err)
		return
	}
	var b hb
	b.raw(`<div class="page-heading"><div class="page-heading-row"><span class="branch">session history</span>`)
	if filtered {
		b.f(`<span class="head-meta"><span class="head-branch">%s</span></span>`, ref.GetName())
	}
	b.raw(`</div><div class="page-heading-row page-heading-row-scroll"><div class="header-buttons">`)
	b.raw(`<a class="toggle" href="/">home</a>`)
	if filtered {
		b.raw(`<a class="toggle" href="/history/" title="sessions of all repos and worktrees">all sessions</a>`)
	}
	b.raw(`</div></div></div>`)
	b.raw(`<div class="dir-list">`)
	now := time.Now()
	for _, e := range resp.GetEntries() {
		b.f(`<a class="dir-row" href="%s"><span class="dir-name">%s</span>`, "/history/"+url.PathEscape(e.GetId()),
			e.GetStarted().AsTime().Local().Format("2006-01-02 15:04"))
		b.f(`<span class="dir-stats">%s</span>`, formatLastUsed(e.GetUpdated().AsTime(), now))
		b.f(`<span class="dir-parent">%s</span>`, historyName(e))
		b.f(`<span class="dir-branch">%s</span>`, e.GetBranch())
		b.raw(`</a>`)
	}
	b.raw(`</div>`)
	if len(resp.GetEntries()) == 0 {
		b.raw(`<p class="empty">No session history yet.</p>`)
	}
	s.page(w, b.String(), "")
}

// historyName is the name of the checkout of an archive, or its
// session.
func historyName(e *hubv1.HistoryRow) string {
	if n := e.GetRef().GetName(); n != "" {
		return n
	}
	return e.GetSession()
}

// historyEntry serves /history/<id>, one archived session.
func (s *Server) historyEntry(w http.ResponseWriter, r *http.Request) {
	resp, err := call(r.Context(), s.hub.GetHistory, &hubv1.GetHistoryRequest{
		Id: r.PathValue("id"),
	})
	if err != nil {
		fail(w, err)
		return
	}
	e := resp.GetEntry()
	var b hb
	b.raw(`<div class="page-heading"><div class="page-heading-row">`)
	b.f(`<span class="branch">%s</span><span class="head-meta">`, historyName(e))
	if e.GetBranch() != "" {
		b.f(`<span class="head-branch">%s</span>`, e.GetBranch())
	}
	b.f(`<span class="stats">%s</span></span></div>`, e.GetStarted().AsTime().Local().Format("2006-01-02 15:04"))
	b.raw(`<div class="page-heading-row page-heading-row-scroll"><div class="header-buttons">`)
	b.raw(`<a class="toggle" href="/">home</a><a class="toggle" href="/history/">history</a>`)
	if ref := e.GetRef(); ref != nil {
		switch resp.GetResume() {
		case hubv1.ResumeMode_RESUME_MODE_PI_SESSION:
			b.f(`<a class="toggle" id="history-continue-btn" href="%s" title="continue this pi conversation in a new session">resume</a>`,
				"/agent"+refURL(ref)+"?"+url.Values{"resume": {e.GetId()}}.Encode())
		case hubv1.ResumeMode_RESUME_MODE_NEW_SESSION:
			b.f(`<button class="toggle" type="button" id="history-resume-btn" data-agent-url="%s" data-history-path="%s" title="start a new agent session for this repo">resume</button>`,
				"/agent"+refURL(ref)+sessionQuery(resp.GetN(), ""), resp.GetTextPath())
		}
	}
	if resp.GetCanForget() {
		b.f(`<button class="toggle danger" type="button" id="history-forget-btn" data-id="%s" title="stop offering this session on the home page">forget</button>`, e.GetId())
	}
	b.raw(`</div></div></div>`)
	if resp.GetTruncated() {
		b.raw(`<p class="selection-reset">The scrollback is too large; this page shows its end.</p>`)
	}
	b.raw(`<div class="term-container"><div class="term-inner">`)
	for _, l := range resp.GetLines() {
		b.raw(`<span class="line">`)
		writeLine(&b, l)
		b.raw(`</span>`)
	}
	b.raw(`</div></div>`)
	s.page(w, b.String(), "")
}
