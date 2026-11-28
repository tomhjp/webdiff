package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// actionsServer is the second listener of `webdiff client`. It does
// the actions that use the credentials of the desktop.
//
// The sandbox is not trusted (see docs/security.md), so the sandbox
// must not be able to start an action. The rules of this server are:
//
//   - It is on a different port from the proxy, thus on a different
//     origin. Script in the pages of the sandbox cannot read its pages
//     or send requests to it with its Origin.
//   - A GET only shows a page. It does no action, and it sends no
//     request with the credentials of the desktop. The pages of the
//     sandbox link to these pages, with the values that the sandbox
//     suggests.
//   - An action is a POST from a form on one of these pages. The POST
//     must have the Origin of this server and the token of this
//     process, which only these pages have.
//   - The pages cannot be framed, and their buttons work only after the
//     page has had the focus for a short time. Thus a page of the
//     sandbox cannot make a user click them by accident.
//   - Errors and results show only on these pages. They do not go back
//     to the sandbox.
type actionsServer struct {
	sender   *githubSender
	upstream *url.URL
	// sshHost is how this device reaches the sandbox with ssh. The
	// editor links always use it, whatever the sandbox suggests.
	sshHost string
	// token is in the forms of the pages, and each POST must have it.
	token string
	// gh posts reviews to GitHub.
	gh gitHubAPI
}

func newActionsServer(sender *githubSender, upstream *url.URL, sshHost string) (*actionsServer, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &actionsServer{
		sender:   sender,
		upstream: upstream,
		sshHost:  sshHost,
		token:    hex.EncodeToString(b),
		gh:       ghCLI{},
	}, nil
}

func (a *actionsServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /github/send", a.sendPage)
	mux.HandleFunc("POST /github/send", a.doSend)
	mux.HandleFunc("POST /github/review", a.reviewPage)
	mux.HandleFunc("POST /github/review/post", a.doReview)
	mux.HandleFunc("GET /open", a.openPage)
	return mux
}

// checkPost returns an error if r is not a POST from a form of this
// server.
func (a *actionsServer) checkPost(w http.ResponseWriter, r *http.Request) error {
	if r.Header.Get("Origin") != "http://"+r.Host {
		return errors.New("the request does not come from a page of the webdiff client")
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return errors.New("the request does not come from a page of the webdiff client")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(a.token)) != 1 {
		return errors.New("the page is old; open it again from webdiff")
	}
	return nil
}

// sendPageData is the data of the "send to github" page.
type sendPageData struct {
	Kind, Name string
	// Branch is the branch name that the page suggests.
	Branch string
	// Head is the SHA of HEAD that the diff page showed.
	Head string
	// Dirty tells that the sandbox says that the working tree has
	// changes.
	Dirty bool
	Info  gitHubInfo
	// Repo is the GitHub repo, from the remote of the checkout, if
	// -github-repos has it.
	Repo string
	// More is the number of commits that the page does not show.
	More int
}

// sendPage shows what a send will do, and a form to start it. It reads
// the checkout from the sandbox, and does nothing more.
func (a *actionsServer) sendPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := sendPageData{
		Kind:   q.Get("kind"),
		Name:   q.Get("name"),
		Branch: q.Get("branch"),
		Head:   q.Get("head"),
		Dirty:  q.Get("dirty") == "1",
	}
	src := &httpCheckout{
		upstream: a.upstream,
		kind:     d.Kind,
		name:     d.Name,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := src.info(ctx)
	if err != nil {
		a.renderError(w, http.StatusBadGateway, "Send to GitHub", fmt.Errorf("read the checkout on the sandbox: %w", err))
		return
	}
	d.Info = info
	if d.Head == "" {
		d.Head = info.Head
	}
	if d.Head != info.Head {
		a.renderError(w, http.StatusConflict, "Send to GitHub", errors.New("HEAD changed on the sandbox; reload the diff page and look at the new commits"))
		return
	}
	repo, err := a.sender.allowedRepo(info.Remote)
	if err != nil {
		a.renderError(w, http.StatusForbidden, "Send to GitHub", err)
		return
	}
	d.Repo = repo
	if len(d.Info.Commits) > maxInfoCommits {
		d.Info.Commits = d.Info.Commits[:maxInfoCommits]
	}
	d.More = max(0, d.Info.Count-len(d.Info.Commits))
	a.render(w, http.StatusOK, sendTmpl, "Send to GitHub", d)
}

// doSend does the send of the form of sendPage.
func (a *actionsServer) doSend(w http.ResponseWriter, r *http.Request) {
	if err := a.checkPost(w, r); err != nil {
		a.renderError(w, http.StatusForbidden, "Send to GitHub", err)
		return
	}
	f := r.PostForm
	src := &httpCheckout{
		upstream: a.upstream,
		kind:     f.Get("kind"),
		name:     f.Get("name"),
	}
	// Pushing a large repo for the first time can take a long time.
	// Do not stop when the browser goes away, because then the next
	// send must do the same work again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Minute)
	defer cancel()
	res, err := a.sender.send(ctx, src, f.Get("branch"), f.Get("head"))
	if err != nil {
		log.Printf("client: send: %v", err)
		a.renderError(w, http.StatusBadGateway, "Send to GitHub", err)
		return
	}
	a.render(w, http.StatusOK, sentTmpl, "Sent to GitHub", res)
}

// maxPostedComments is the most comments that one review can have.
const maxPostedComments = 500

// reviewPageComment is a comment as the review page shows it.
type reviewPageComment struct {
	Location string
	// Author is the name of the agent that wrote the comment, as the
	// sandbox reports it.
	Author string
	Text   string
}

// reviewPageData is the data of the page that posts review comments to
// a pull request.
type reviewPageData struct {
	Repo, Head, Kind, Name string
	// PR is the number or URL of the pull request that the diff page
	// suggests.
	PR      string
	Pending bool
	// Partial tells that the sandbox says that the diff page does not
	// show the diff of the pull request.
	Partial  bool
	Comments []reviewPageComment
	// Agents is the number of comments that the sandbox says agents
	// wrote.
	Agents int
	// Request is the request as JSON, for the form. The client makes
	// it from the comments that the page shows.
	Request string
}

// parseReviewRequest parses the JSON of a review request, and keeps
// only the fields and the comments that the client uses.
func parseReviewRequest(s string) (gitHubCommentsRequest, error) {
	var in gitHubCommentsRequest
	if err := json.Unmarshal([]byte(s), &in); err != nil {
		return gitHubCommentsRequest{}, fmt.Errorf("bad review request: %w", err)
	}
	out := gitHubCommentsRequest{
		Kind: in.Kind,
		Name: in.Name,
		Head: in.Head,
	}
	for _, c := range in.Comments {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		out.Comments = append(out.Comments, Comment{
			File:    c.File,
			OldLine: c.OldLine,
			NewLine: c.NewLine,
			Text:    c.Text,
			Author:  c.Author,
		})
	}
	if len(out.Comments) == 0 {
		return gitHubCommentsRequest{}, errors.New("no comments to send")
	}
	if len(out.Comments) > maxPostedComments {
		return gitHubCommentsRequest{}, fmt.Errorf("too many comments (%d); the limit is %d", len(out.Comments), maxPostedComments)
	}
	return out, nil
}

// reviewPage shows the comments that the diff page gives, and a form to
// post them as a review. The diff page sends a form to it from another
// origin, so it does not check the origin or the token. It reads the
// checkout from the sandbox, and does nothing more.
func (a *actionsServer) reviewPage(w http.ResponseWriter, r *http.Request) {
	const title = "Send review to GitHub"
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseForm(); err != nil {
		a.renderError(w, http.StatusBadRequest, title, err)
		return
	}
	req, err := parseReviewRequest(r.PostForm.Get("request"))
	if err != nil {
		a.renderError(w, http.StatusBadRequest, title, err)
		return
	}
	src := &httpCheckout{
		upstream: a.upstream,
		kind:     req.Kind,
		name:     req.Name,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := src.info(ctx)
	if err != nil {
		a.renderError(w, http.StatusBadGateway, title, fmt.Errorf("read the checkout on the sandbox: %w", err))
		return
	}
	if req.Head == "" || req.Head != info.Head {
		a.renderError(w, http.StatusConflict, title, errors.New("HEAD changed on the sandbox; reload the diff page and look at the new commits"))
		return
	}
	repo, err := a.sender.allowedRepo(info.Remote)
	if err != nil {
		a.renderError(w, http.StatusForbidden, title, err)
		return
	}
	enc, err := json.Marshal(req)
	if err != nil {
		a.renderError(w, http.StatusInternalServerError, title, err)
		return
	}
	d := reviewPageData{
		Repo:    repo,
		Head:    req.Head,
		Kind:    req.Kind,
		Name:    req.Name,
		PR:      r.PostForm.Get("pr"),
		Pending: r.PostForm.Get("pending") == "1",
		Partial: r.PostForm.Get("view") != "full",
		Request: string(enc),
	}
	for _, c := range req.Comments {
		d.Comments = append(d.Comments, reviewPageComment{
			Location: commentLocation(c),
			Author:   c.Author,
			Text:     c.Text,
		})
		if c.Author != "" {
			d.Agents++
		}
	}
	a.render(w, http.StatusOK, reviewTmpl, title, d)
}

// prNumberRE matches the number or the URL of a pull request.
var prNumberRE = regexp.MustCompile(`(?:^#?|/pull/)(\d+)(?:[/#?].*)?$`)

// doReview posts the review of the form of reviewPage.
func (a *actionsServer) doReview(w http.ResponseWriter, r *http.Request) {
	const title = "Send review to GitHub"
	if err := a.checkPost(w, r); err != nil {
		a.renderError(w, http.StatusForbidden, title, err)
		return
	}
	f := r.PostForm
	req, err := parseReviewRequest(f.Get("request"))
	if err != nil {
		a.renderError(w, http.StatusBadRequest, title, err)
		return
	}
	if v := strings.TrimSpace(f.Get("pr")); v != "" {
		m := prNumberRE.FindStringSubmatch(v)
		if m == nil {
			a.renderError(w, http.StatusBadRequest, title, fmt.Errorf("%q is not the number or the URL of a pull request", v))
			return
		}
		req.PR, _ = strconv.Atoi(m[1])
	}
	req.Pending = f.Get("pending") == "1"
	src := &httpCheckout{
		upstream: a.upstream,
		kind:     req.Kind,
		name:     req.Name,
	}
	// Do not stop when the browser goes away, because then the user
	// does not know if GitHub has the review.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	res, err := a.sender.postReview(ctx, a.gh, src, req)
	if err != nil {
		log.Printf("client: review: %v", err)
		a.renderError(w, http.StatusBadGateway, title, err)
		return
	}
	a.render(w, http.StatusOK, reviewedTmpl, "Review sent to GitHub", res)
}

// openPageData is the data of the page that opens a checkout in an
// app.
type openPageData struct {
	App  string
	Host string
	// Path is the directory, or the file and line, as text.
	Path string
	URL  template.URL
}

// openPage shows a link that opens a checkout on the sandbox in Zed, VS
// Code, or Ghostty. The link always uses a.sshHost, and the page
// accepts only plain absolute paths. The user must click the link.
func (a *actionsServer) openPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d, err := openTarget(a.sshHost, q.Get("app"), q.Get("dir"), q.Get("file"), q.Get("line"))
	if err != nil {
		a.renderError(w, http.StatusBadRequest, "Open", err)
		return
	}
	a.render(w, http.StatusOK, openTmpl, "Open in "+d.App, d)
}

var (
	// openDirRE is the same as the check of the webdiff:// handler
	// (deploy/install-url-handler.sh).
	openDirRE = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]*$`)
	sshHostRE = regexp.MustCompile(`^[A-Za-z0-9._@-]+$`)
)

func validSSHHost(h string) bool {
	return sshHostRE.MatchString(h) && !strings.HasPrefix(h, "-")
}

// openTarget returns the link that opens dir, or file at line in dir,
// on host in app. file and line are optional.
func openTarget(host, app, dir, file, line string) (openPageData, error) {
	if !validSSHHost(host) {
		return openPageData{}, fmt.Errorf("bad ssh host %q", host)
	}
	if len(dir) > 4096 || !openDirRE.MatchString(dir) {
		return openPageData{}, fmt.Errorf("refusing directory %q", dir)
	}
	for _, seg := range strings.Split(dir, "/") {
		if seg == "." || seg == ".." {
			return openPageData{}, fmt.Errorf("refusing directory %q", dir)
		}
	}
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" {
		dir = "/"
	}
	target, shown := dir, dir
	if file != "" && app != "ghostty" {
		if len(file) > 4096 {
			return openPageData{}, errors.New("file name too long")
		}
		segs := strings.Split(file, "/")
		for i, seg := range segs {
			if seg == "" || seg == "." || seg == ".." || strings.ContainsFunc(seg, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return openPageData{}, fmt.Errorf("refusing file %q", file)
			}
			segs[i] = url.PathEscape(seg)
		}
		n := 1
		if line != "" {
			v, err := strconv.Atoi(line)
			if err != nil || v < 1 || v > 1e7 {
				return openPageData{}, fmt.Errorf("bad line %q", line)
			}
			n = v
		}
		// VS Code opens a remote path as a file only with a
		// ":line" suffix (see editorFileTarget).
		target = strings.TrimSuffix(dir, "/") + "/" + strings.Join(segs, "/") + ":" + strconv.Itoa(n)
		shown = strings.TrimSuffix(dir, "/") + "/" + file + ":" + strconv.Itoa(n)
	}
	d := openPageData{
		Host: host,
		Path: shown,
	}
	switch app {
	case "zed":
		d.App = "Zed"
		d.URL = template.URL("zed://ssh/" + host + target)
	case "vscode":
		d.App = "VS Code"
		d.URL = template.URL("vscode://vscode-remote/ssh-remote+" + host + target)
	case "ghostty":
		d.App = "Ghostty"
		d.URL = template.URL("webdiff://ghostty?host=" + url.QueryEscape(host) + "&dir=" + url.QueryEscape(dir))
	default:
		return openPageData{}, fmt.Errorf("unknown app %q", app)
	}
	return d, nil
}

func (a *actionsServer) renderError(w http.ResponseWriter, status int, title string, err error) {
	a.render(w, status, errorTmpl, title, err.Error())
}

// render writes a page of the actions server with security headers.
func (a *actionsServer) render(w http.ResponseWriter, status int, t *template.Template, title string, data any) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	nonce := base64.StdEncoding.EncodeToString(b)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'nonce-"+nonce+"'; script-src 'nonce-"+nonce+"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	err := t.ExecuteTemplate(w, "page", struct {
		Title string
		Nonce string
		Token string
		Data  any
	}{
		Title: title,
		Nonce: nonce,
		Token: a.token,
		Data:  data,
	})
	if err != nil {
		log.Printf("client: render %s: %v", title, err)
	}
}

// actionsLayout is the layout of all pages of the actions server. The
// script turns on the controls with class "wait" only after the page
// has had the focus for some time, and turns them off when the page
// loses the focus. This stops a page of the sandbox that opens this
// page under the pointer of the user during a double click.
const actionsLayout = `{{define "page"}}<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · webdiff client</title>
<style nonce="{{.Nonce}}">
body{font:15px/1.45 system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;color:#1d1d1f;background:#fff}
@media (prefers-color-scheme:dark){body{color:#e8e8e8;background:#1b1b1b}a{color:#8ab4f8}input{background:#2a2a2a;color:inherit}}
h1{font-size:1.3rem}
.who{font-size:.85rem;opacity:.7;border-left:3px solid #888;padding-left:.6rem}
dl{display:grid;grid-template-columns:max-content 1fr;gap:.3rem 1rem}dt{font-weight:600}dd{margin:0;word-break:break-all}
code,pre{font-family:ui-monospace,monospace;font-size:.9em}
pre{white-space:pre-wrap;word-break:break-word;border:1px solid #8884;padding:.6rem;max-height:20rem;overflow:auto}
.warn{color:#b35900}.err{color:#c00;white-space:pre-wrap}
input[type=text]{font:inherit;padding:.3rem;width:100%;box-sizing:border-box}
button,.button{font:inherit;padding:.45rem 1.1rem;margin-top:1rem;cursor:pointer;display:inline-block}
.wait{pointer-events:none;opacity:.4}
ol.comments{padding-left:1.4rem}ol.comments li{margin-bottom:.8rem}ol.comments pre{margin:.3rem 0 0}
.agent{font-size:.85rem;color:#b35900}
</style>
</head>
<body>
<h1>{{.Title}}</h1>
<p class="who">This page is from the webdiff client on this computer, not from the sandbox. Check the details before you continue.</p>
{{template "content" .}}
<script nonce="{{.Nonce}}">
(function(){
  var els=document.querySelectorAll('.wait'),t=null;
  function set(on){els.forEach(function(e){e.classList.toggle('wait',!on);if(e.tagName==='BUTTON')e.disabled=!on})}
  function off(){clearTimeout(t);t=null;set(false)}
  function arm(){if(t||document.visibilityState!=='visible'||!document.hasFocus())return;t=setTimeout(function(){set(true)},800)}
  window.addEventListener('focus',arm);window.addEventListener('blur',off);
  document.addEventListener('visibilitychange',function(){document.visibilityState==='visible'?arm():off()});
  document.querySelectorAll('a.open').forEach(function(e){e.addEventListener('click',function(){setTimeout(function(){window.close()},1000)})});
  arm();
})();
</script>
</body>
</html>{{end}}`

func actionsTemplate(content string) *template.Template {
	return template.Must(template.Must(template.New("").Parse(actionsLayout)).Parse(content))
}

var sendTmpl = actionsTemplate(`{{define "content"}}{{with .Data}}
<dl>
<dt>GitHub repo</dt><dd><code>{{.Repo}}</code> (allowed by -github-repos)</dd>
<dt>Commit</dt><dd><code>{{.Head}}</code> (HEAD of the checkout on the sandbox)</dd>
<dt>Checkout</dt><dd><code>{{.Kind}}/{{.Name}}</code></dd>
</dl>
{{if .Info.Commits}}<p>The sandbox reports these commits after <code>{{.Info.MainRef}}</code>:</p>
<pre>{{range .Info.Commits}}{{printf "%.12s" .SHA}} {{.Subject}}
{{end}}{{if .More}}… and {{.More}} more
{{end}}</pre>{{end}}
{{if .Dirty}}<p class="warn">The sandbox says that the working tree has changes that are not committed. They are not sent.</p>{{end}}
<form method="post" action="/github/send">
<input type="hidden" name="token" value="{{$.Token}}">
<input type="hidden" name="kind" value="{{.Kind}}">
<input type="hidden" name="name" value="{{.Name}}">
<input type="hidden" name="head" value="{{.Head}}">
<label>Branch on GitHub<br><input type="text" name="branch" value="{{.Branch}}" required autocomplete="off" autocapitalize="off" spellcheck="false"></label>
<p>This replaces the branch on GitHub if it is there. webdiff does not send to the default branch of the repo.</p>
<button type="submit" class="wait" disabled>Send to GitHub</button>
</form>
{{end}}{{end}}`)

var sentTmpl = actionsTemplate(`{{define "content"}}{{with .Data}}
<p>Sent <code>{{printf "%.12s" .Head}}</code> to <code>{{.Repo}}</code> branch <code>{{.Branch}}</code>.</p>
<p><a href="{{.CompareURL}}" rel="noopener noreferrer">Compare on GitHub</a></p>
{{end}}{{end}}`)

var openTmpl = actionsTemplate(`{{define "content"}}{{with .Data}}
<dl>
<dt>App</dt><dd>{{.App}}</dd>
<dt>Host</dt><dd><code>{{.Host}}</code> (from -ssh-host)</dd>
<dt>Path</dt><dd><code>{{.Path}}</code></dd>
</dl>
<a class="button open wait" href="{{.URL}}">Open in {{.App}}</a>
{{end}}{{end}}`)

var reviewTmpl = actionsTemplate(`{{define "content"}}{{with .Data}}
<dl>
<dt>GitHub repo</dt><dd><code>{{.Repo}}</code> (allowed by -github-repos)</dd>
<dt>Commit</dt><dd><code>{{.Head}}</code> (HEAD of the checkout on the sandbox)</dd>
<dt>Checkout</dt><dd><code>{{.Kind}}/{{.Name}}</code></dd>
</dl>
{{if .Partial}}<p class="warn">The diff page does not show the diff of the pull request, so the line numbers on GitHub can be different.</p>{{end}}
<p>GitHub shows all these comments as your review{{if .Agents}}, with no mark for the {{.Agents}} that the sandbox says agents wrote{{end}}. Read each one:</p>
<ol class="comments">{{range .Comments}}
<li><div class="loc"><code>{{.Location}}</code>{{if .Author}} <span class="agent">from {{.Author}} (agent)</span>{{end}}</div><pre>{{.Text}}</pre></li>{{end}}
</ol>
<form method="post" action="/github/review/post">
<input type="hidden" name="token" value="{{$.Token}}">
<input type="hidden" name="request" value="{{.Request}}">
<label>Pull request (number or URL; empty finds the open pull request whose head is the commit)<br><input type="text" name="pr" value="{{.PR}}" autocomplete="off" autocapitalize="off" spellcheck="false"></label>
<p><label><input type="checkbox" name="pending" value="1"{{if .Pending}} checked{{end}}> pending review (submit it on GitHub)</label></p>
<button type="submit" class="wait" disabled>Post review</button>
</form>
{{end}}{{end}}`)

var reviewedTmpl = actionsTemplate(`{{define "content"}}{{with .Data}}
<p>Sent the review to <code>{{.Repo}}</code> pull request #{{.PR}}: {{.Inline}} inline, {{.InBody}} in the body.</p>
<p><a href="{{.URL}}" rel="noopener noreferrer">Open on GitHub</a></p>
<p>Clear the sent comments on the diff page.</p>
{{end}}{{end}}`)

var errorTmpl = actionsTemplate(`{{define "content"}}<p class="err">{{.Data}}</p>{{end}}`)
