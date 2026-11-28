package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
