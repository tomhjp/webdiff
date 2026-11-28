package main

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// TestInfoDoesNotFollowRedirects makes sure that the sandbox cannot use
// a redirect to make the laptop read another host and return the
// response (docs/security.md, rule 1).
func TestInfoDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	laptopOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "LAPTOP-ONLY", http.StatusForbidden)
	}))
	defer laptopOnly.Close()
	sandbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, laptopOnly.URL+"/x", http.StatusFound)
	}))
	defer sandbox.Close()
	u, _ := url.Parse(sandbox.URL)
	src := &httpCheckout{
		upstream: u,
		kind:     "repos",
		name:     "x",
	}
	_, err := src.info(context.Background())
	if err == nil || strings.Contains(err.Error(), "LAPTOP-ONLY") {
		t.Errorf("info error = %v", err)
	}

	// git does not follow the redirect either.
	c := &cacheRepo{
		ctx: context.Background(),
		dir: t.TempDir(),
	}
	if _, err := c.git("init", "--bare", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := c.fetchCheckout(src, gitHubInfo{Head: "abc"}); err == nil {
		t.Errorf("fetch through a redirect: no error")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the other host got %d requests", n)
	}
}

func TestRepoAllowlist(t *testing.T) {
	l, err := parseRepoAllowlist(" Tailscale/*, tomhjp/webdiff ,")
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]bool{
		"tailscale/corp":  true,
		"tailscale/x":     true,
		"tomhjp/webdiff":  true,
		"tomhjp/other":    false,
		"tailscalex/corp": false,
		"evil/tailscale":  false,
	} {
		if got := l.allows(repo); got != want {
			t.Errorf("allows(%q) = %v, want %v", repo, got, want)
		}
	}
	for _, bad := range []string{"x", "*/*", "../x", "a/b/c", "a/.."} {
		if _, err := parseRepoAllowlist(bad); err == nil {
			t.Errorf("parseRepoAllowlist(%q): no error", bad)
		}
	}
	s := &githubSender{}
	if _, err := s.allowedRepo("git@github.com:o/n.git"); err == nil || !strings.Contains(err.Error(), "-github-repos") {
		t.Errorf("empty allowlist: err = %v", err)
	}
}

// sendFixture is a sandbox server with the repo "proj", and a bare repo
// that stands in for GitHub.
type sendFixture struct {
	repo     string
	shas     []string
	upstream *url.URL
	github   string
	remote   string
	sender   *githubSender
}

func newSendFixture(t *testing.T) *sendFixture {
	t.Helper()
	repo, _, shas := newTestRepo(t)
	oldRoot, oldWorktrees := rootDir, worktreesRoot
	rootDir = filepath.Dir(repo)
	worktreesRoot = filepath.Join(rootDir, "wt")
	t.Cleanup(func() {
		rootDir, worktreesRoot = oldRoot, oldWorktrees
	})
	mux := http.NewServeMux()
	registerGitRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	upstream, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	github := filepath.Join(filepath.Dir(rootDir), "github")
	return &sendFixture{
		repo:     repo,
		shas:     shas,
		upstream: upstream,
		github:   github,
		remote:   filepath.Join(github, "owner", "proj.git"),
		sender: &githubSender{
			upstream:  upstream,
			urlFormat: github + "/{repo}.git",
			cacheDir:  t.TempDir(),
			repos:     repoAllowlist{"owner/proj"},
		},
	}
}

func (f *sendFixture) githubRef(ref string) string {
	out, err := exec.Command("git", "-C", f.remote, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TestSendChecksTargetOnLaptop makes sure that the sandbox cannot
// select the repo or the default branch.
func TestSendChecksTargetOnLaptop(t *testing.T) {
	f := newSendFixture(t)
	src := &httpCheckout{
		upstream: f.upstream,
		kind:     "repos",
		name:     "proj",
	}
	ctx := context.Background()
	head := f.shas[2]

	// The default branch on GitHub is "release". The sandbox reports
	// "main", but the sender asks GitHub.
	for _, args := range [][]string{
		{"update-ref", "refs/heads/release", f.githubRef("refs/heads/main")},
		{"symbolic-ref", "HEAD", "refs/heads/release"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", f.remote}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if _, err := f.sender.send(ctx, src, "release", head); err == nil {
		t.Errorf("send to the default branch on GitHub: no error")
	}
	if f.githubRef("refs/heads/release") != f.githubRef("refs/heads/main") {
		t.Errorf("the default branch changed")
	}
	res, err := f.sender.send(ctx, src, "tomhjp/x", head)
	if err != nil {
		t.Fatal(err)
	}
	if res.CompareURL != "https://github.com/owner/proj/compare/release...tomhjp/x" {
		t.Errorf("compare URL = %q", res.CompareURL)
	}

	// A repo that is not in the allowlist.
	f.sender.repos = repoAllowlist{"other/*"}
	if _, err := f.sender.send(ctx, src, "tomhjp/y", head); err == nil {
		t.Errorf("send to a repo that is not allowed: no error")
	}
	if f.githubRef("refs/heads/tomhjp/y") != "" {
		t.Errorf("a repo that is not allowed changed")
	}
}

func TestActionsServerSend(t *testing.T) {
	f := newSendFixture(t)
	a, err := newActionsServer(f.sender, f.upstream, "slop")
	if err != nil {
		t.Fatal(err)
	}
	h := a.handler()
	head := f.shas[2]

	// A GET shows the page, and does not send.
	r := httptest.NewRequest(http.MethodGet, "http://webdiff:8081/github/send?kind=repos&name=proj&branch=tomhjp/feature&head="+head, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	page := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(page, "owner/proj") || !strings.Contains(page, a.token) || !strings.Contains(page, "add c") {
		t.Fatalf("send page: %d: %s", w.Code, page)
	}
	if got := w.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") || !strings.Contains(got, "form-action 'self'") {
		t.Errorf("CSP = %q", got)
	}
	if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" {
		t.Errorf("headers = %v", w.Header())
	}
	if f.githubRef("refs/heads/tomhjp/feature") != "" {
		t.Fatalf("GET sent the branch")
	}

	post := func(origin, site, token string) *httptest.ResponseRecorder {
		form := url.Values{
			"token":  {token},
			"kind":   {"repos"},
			"name":   {"proj"},
			"branch": {"tomhjp/feature"},
			"head":   {head},
		}
		r := httptest.NewRequest(http.MethodPost, "http://webdiff:8081/github/send", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		name, origin, site, token string
	}{
		{"no origin", "", "", a.token},
		{"proxy origin", "http://webdiff", "same-site", a.token},
		{"other site", "http://evil.example", "cross-site", a.token},
		{"no token", "http://webdiff:8081", "same-origin", ""},
		{"bad token", "http://webdiff:8081", "same-origin", "x" + a.token[1:]},
		{"spoofed origin", "http://webdiff:8081", "same-site", a.token},
	} {
		if w := post(tc.origin, tc.site, tc.token); w.Code != http.StatusForbidden {
			t.Errorf("%s: status %d", tc.name, w.Code)
		}
		if f.githubRef("refs/heads/tomhjp/feature") != "" {
			t.Fatalf("%s: sent the branch", tc.name)
		}
	}
	w = post("http://webdiff:8081", "same-origin", a.token)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "compare/main...tomhjp/feature") {
		t.Fatalf("send: %d: %s", w.Code, w.Body)
	}
	if f.githubRef("refs/heads/tomhjp/feature") != head {
		t.Errorf("branch not sent")
	}
}

func TestOpenTarget(t *testing.T) {
	good := []struct {
		app, dir, file, line, want string
	}{
		{"zed", "/home/u/ai/wt/x", "", "", "zed://ssh/slop/home/u/ai/wt/x"},
		{"vscode", "/home/u/ai/wt/x/", "", "", "vscode://vscode-remote/ssh-remote+slop/home/u/ai/wt/x"},
		{"vscode", "/home/u/x", "a b/c#d.go", "12", "vscode://vscode-remote/ssh-remote+slop/home/u/x/a%20b/c%23d.go:12"},
		{"zed", "/home/u/x", "a.go", "", "zed://ssh/slop/home/u/x/a.go:1"},
		{"ghostty", "/home/u/x", "a.go", "3", "webdiff://ghostty?host=slop&dir=%2Fhome%2Fu%2Fx"},
	}
	for _, tc := range good {
		d, err := openTarget("slop", tc.app, tc.dir, tc.file, tc.line)
		if err != nil || string(d.URL) != tc.want {
			t.Errorf("openTarget(%q, %q, %q, %q) = %q, %v, want %q", tc.app, tc.dir, tc.file, tc.line, d.URL, err, tc.want)
		}
	}
	bad := []struct {
		host, app, dir, file, line string
	}{
		{"slop", "zed", "relative", "", ""},
		{"slop", "zed", "/a/../etc", "", ""},
		{"slop", "zed", "/a'b", "", ""},
		{"slop", "zed", "/a?b", "", ""},
		{"slop", "vscode", "/a", "../x", ""},
		{"slop", "vscode", "/a", "x\n", ""},
		{"slop", "vscode", "/a", "x", "-1"},
		{"slop", "other", "/a", "", ""},
		{"-oProxyCommand=x", "zed", "/a", "", ""},
		{"evil/host", "zed", "/a", "", ""},
	}
	for _, tc := range bad {
		if d, err := openTarget(tc.host, tc.app, tc.dir, tc.file, tc.line); err == nil {
			t.Errorf("openTarget(%+v) = %q, want an error", tc, d.URL)
		}
	}

	// The page needs a click: the link is not followed, and it is
	// disabled until the script turns it on.
	a, err := newActionsServer(&githubSender{}, &url.URL{}, "slop")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://webdiff:8081/open?app=vscode&dir=/home/u/x", nil))
	body, _ := io.ReadAll(w.Body)
	if w.Code != http.StatusOK || !regexp.MustCompile(`<a class="button open wait" href="vscode://vscode-remote/ssh-remote&#43;slop/home/u/x">`).Match(body) {
		t.Errorf("open page: %d: %s", w.Code, body)
	}
}

func TestClientActionsBase(t *testing.T) {
	for v, want := range map[string]string{
		"":                        "",
		"1":                       "",
		"http://webdiff:8081":     "http://webdiff:8081",
		"http://webdiff:8081/":    "http://webdiff:8081",
		"http://100.64.0.1:81":    "http://100.64.0.1:81",
		"javascript:alert(1)":     "",
		"http://webdiff:8081/x":   "",
		"http://u@webdiff:8081":   "",
		"https://webdiff:8081":    "",
		"http://webdiff:8081?x=1": "",
		`http://web"diff:81`:      "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(clientHeader, v)
		if got := clientActionsBase(r); got != want {
			t.Errorf("clientActionsBase(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestCheckNotWildcard(t *testing.T) {
	for host, ok := range map[string]bool{
		"100.64.0.1": true,
		"127.0.0.1":  true,
		"::1":        true,
		"localhost":  true,
		"":           false,
		"0.0.0.0":    false,
		"::":         false,
		"[::]":       false,
	} {
		if err := checkNotWildcard(host); (err == nil) != ok {
			t.Errorf("checkNotWildcard(%q) = %v", host, err)
		}
	}
}

// TestActionsServerReview makes sure that the review page shows all the
// comments, and that only a POST from that page posts them.
func TestActionsServerReview(t *testing.T) {
	f := newSendFixture(t)
	gh := &fakeGitHub{
		responses: map[string]string{
			"GET repos/owner/proj/pulls/7":                    `{"number": 7, "state": "open", "html_url": "https://github.com/owner/proj/pull/7", "head": {"sha": "` + f.shas[2] + `"}}`,
			"GET repos/owner/proj/pulls/7/files?per_page=100": `[]`,
			"POST repos/owner/proj/pulls/7/reviews":           `{"id": 1, "html_url": "https://github.com/owner/proj/pull/7#pullrequestreview-1"}`,
		},
	}
	a, err := newActionsServer(f.sender, f.upstream, "slop")
	if err != nil {
		t.Fatal(err)
	}
	a.gh = gh
	h := a.handler()
	request := `{"kind":"repos","name":"proj","head":"` + f.shas[2] + `","comments":[` +
		`{"file":"a","newLine":"1","text":"mine"},` +
		`{"text":"<script>alert(1)</script>","author":"pi"},` +
		`{"text":"   "}]}`

	// The diff page sends the form from the proxy origin, with no
	// token. The page shows the comments, and posts nothing.
	form := url.Values{
		"request": {request},
		"pr":      {"7"},
		"view":    {"full"},
	}
	r := httptest.NewRequest(http.MethodPost, "http://webdiff:8081/github/review", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://webdiff:8080")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	page := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("review page: %d: %s", w.Code, page)
	}
	for _, want := range []string{"owner/proj", "<pre>mine</pre>", "&lt;script&gt;alert(1)&lt;/script&gt;", "from pi (agent)", "with no mark for the 1 that the sandbox says agents wrote", `name="pr" value="7"`, a.token} {
		if !strings.Contains(page, want) {
			t.Errorf("review page has no %q", want)
		}
	}
	if strings.Contains(page, "<script>alert") {
		t.Errorf("review page has the script of a comment")
	}
	if len(gh.calls) != 0 {
		t.Fatalf("the review page called GitHub: %v", gh.calls)
	}
	m := regexp.MustCompile(`name="request" value="([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no request in the form")
	}
	laptopRequest := html.UnescapeString(m[1])

	post := func(origin, token string) int {
		form := url.Values{
			"token":   {token},
			"request": {laptopRequest},
			"pr":      {"https://github.com/owner/proj/pull/7/files"},
			"pending": {"1"},
		}
		r := httptest.NewRequest(http.MethodPost, "http://webdiff:8081/github/review/post", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := post("http://webdiff:8080", a.token); code != http.StatusForbidden {
		t.Errorf("post from the proxy origin: %d", code)
	}
	if code := post("http://webdiff:8081", ""); code != http.StatusForbidden {
		t.Errorf("post with no token: %d", code)
	}
	if len(gh.calls) != 0 {
		t.Fatalf("a refused post called GitHub: %v", gh.calls)
	}
	if code := post("http://webdiff:8081", a.token); code != http.StatusOK {
		t.Fatalf("post: %d", code)
	}
	review, ok := gh.posted.(gitHubReview)
	if !ok || review.Event != "" || !strings.Contains(review.Body, "mine") || !strings.Contains(review.Body, "alert(1)") {
		t.Errorf("posted review = %+v", gh.posted)
	}
}

func TestDetectRepos(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	repo := func(name string, remotes ...string) string {
		p := filepath.Join(dir, name)
		git("init", "-q", p)
		for i, r := range remotes {
			git("-C", p, "remote", "add", "r"+strconv.Itoa(i), r)
		}
		return p
	}
	repo("corp", "git@github.com:Tailscale/Corp.git")
	repo("web", "https://github.com/tomhjp/webdiff", "git@gitlab.com:other/thing.git")
	gh := repo("short", "gh:owner/short")
	git("-C", gh, "config", "url.git@github.com:.insteadOf", "gh:")
	repo("proxy", "git://rogitproxy.corp.ts.net/tailscale/private.git")
	repo("dup", "ssh://git@github.com/tailscale/corp.git")
	if err := os.Mkdir(filepath.Join(dir, "plain"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := detectRepos(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := repoAllowlist{"owner/short", "tailscale/corp", "tomhjp/webdiff"}
	if !slices.Equal(got, want) {
		t.Errorf("detectRepos = %v, want %v", got, want)
	}

	if got, err := detectRepos(filepath.Join(dir, "missing")); err != nil || len(got) != 0 {
		t.Errorf("missing dir: %v, %v", got, err)
	}

	s := &githubSender{
		repos:    repoAllowlist{"extra/*"},
		reposDir: dir,
	}
	for remote, ok := range map[string]bool{
		"git@github.com:tailscale/corp.git":                  true,
		"git://rogitproxy.corp.ts.net/tailscale/corp.git":    true,
		"git@github.com:extra/any.git":                       true,
		"git@github.com:tailscale/private.git":               false,
		"git@github.com:other/thing.git":                     false,
		"git://rogitproxy.corp.ts.net/tailscale/private.git": false,
	} {
		if _, err := s.allowedRepo(remote); (err == nil) != ok {
			t.Errorf("allowedRepo(%q) = %v, want ok %v", remote, err, ok)
		}
	}
}

func TestGitHubComRepo(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:o/n.git":              "o/n",
		"GitHub.com:o/n":                      "o/n",
		"https://github.com/o/n":              "o/n",
		"ssh://git@github.com:22/o/n":         "o/n",
		"https://github.com.evil/o/n":         "",
		"git@github.com.evil:o/n":             "",
		"git@gitlab.com:o/n":                  "",
		"https://evil.example/github.com/o/n": "",
		"/local/path/o/n":                     "",
	} {
		got, ok := gitHubComRepo(remote)
		if got != want || ok != (want != "") {
			t.Errorf("gitHubComRepo(%q) = %q, %v, want %q", remote, got, ok, want)
		}
	}
}
