package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// githubSender sends the branch of a sandbox checkout to GitHub, with
// the git credentials of the desktop. It fetches the commits from the
// sandbox into a bare repo in the cache directory of the desktop, and
// pushes them from there. The user's own checkouts do not change.
//
// The bare repo stays between sends, so that each send fetches only
// the new objects. It is a cache: it is safe to delete it.
//
// The sandbox is not trusted (see docs/security.md). Thus the sender
// does not let the sandbox select the target: the GitHub repo must be
// in repos, and the sender gets the default branch from GitHub.
type githubSender struct {
	upstream *url.URL
	// urlFormat is the URL to push to. "{repo}" in it changes to the
	// owner/name of the GitHub repo.
	urlFormat string
	// cacheDir holds a bare repo for each GitHub repo, at
	// <cacheDir>/<owner>/<name>.git.
	cacheDir string
	// repos are the GitHub repos that the sender can push to and
	// fetch from, from -github-repos.
	repos repoAllowlist
	// reposDir is a directory of checkouts on the laptop, or "". The
	// GitHub repos of their remotes are also allowed. They are data of
	// the laptop, so they are not under the control of the sandbox.
	reposDir string

	// mu makes sure that only one send runs at a time.
	mu sync.Mutex

	// detectMu guards detected and detectedAt, the cache of the repos
	// in reposDir.
	detectMu   sync.Mutex
	detected   repoAllowlist
	detectedAt time.Time
}

// reposDirUsage is the usage of the -repos-dir flag.
const reposDirUsage = "directory of your git checkouts on this computer; the GitHub repos of their remotes are allowed, in addition to -github-repos; empty turns this off"

// defaultReposDir returns ~/ai, the default of -repos-dir.
func defaultReposDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "ai")
}

// detectCacheTime is how long allowlist uses the repos that it found in
// reposDir. After that, it looks again, so that a new clone counts.
const detectCacheTime = time.Minute

// allowlist returns the GitHub repos that the sender can use: s.repos
// and the repos of the checkouts in s.reposDir.
func (s *githubSender) allowlist() repoAllowlist {
	l := slices.Clone(s.repos)
	if s.reposDir == "" {
		return l
	}
	s.detectMu.Lock()
	defer s.detectMu.Unlock()
	if s.detectedAt.IsZero() || time.Since(s.detectedAt) > detectCacheTime {
		d, err := detectRepos(s.reposDir)
		if err != nil {
			log.Printf("client: find the GitHub repos in %s: %v", s.reposDir, err)
		}
		s.detected, s.detectedAt = d, time.Now()
	}
	return append(l, s.detected...)
}

// detectRepos returns the GitHub repos of the remotes of the git
// checkouts in dir: the directories in dir that have a .git. Only
// remotes on github.com count. Remote URLs are as git shows them, after
// url.<base>.insteadOf. A missing dir has no repos.
func detectRepos(dir string) (repoAllowlist, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var l repoAllowlist
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(p, ".git")); err != nil {
			continue
		}
		cmd := exec.Command("git", "-C", p, "remote", "-v")
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(out)) {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			repo, ok := gitHubComRepo(f[1])
			if ok && !seen[repo] {
				seen[repo] = true
				l = append(l, repo)
			}
		}
	}
	slices.Sort(l)
	return l, nil
}

// gitHubComRepo returns the owner/name of the remote URL remote, if
// its host is github.com.
func gitHubComRepo(remote string) (string, bool) {
	var host string
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		host = u.Hostname()
	} else if i := strings.Index(remote, ":"); i > 0 && !strings.Contains(remote[:i], "/") {
		// The scp form, for example "git@github.com:owner/name.git".
		host = remote[:i]
		if j := strings.LastIndex(host, "@"); j >= 0 {
			host = host[j+1:]
		}
	}
	if !strings.EqualFold(host, "github.com") {
		return "", false
	}
	repo, err := gitHubRepo(remote)
	if err != nil {
		return "", false
	}
	return strings.ToLower(repo), true
}

// gitHubSendRequest is the body of POST /_local/github/send.
type gitHubSendRequest struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Branch is the name of the branch on GitHub.
	Branch string `json:"branch"`
	// Head is the SHA of HEAD that the diff page showed. The send
	// fails if HEAD is different, so that only reviewed commits go to
	// GitHub.
	Head string `json:"head"`
}

// gitHubSendResponse is the response of POST /_local/github/send.
type gitHubSendResponse struct {
	// Repo is the owner/name of the GitHub repo.
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	// CompareURL is the GitHub page that compares the branch with the
	// main branch.
	CompareURL string `json:"compareURL"`
}

func (s *githubSender) handleSend(w http.ResponseWriter, r *http.Request) {
	var req gitHubSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad JSON: "+err.Error(), nil)
		return
	}
	// Pushing a large repo for the first time can take a long time.
	// Do not stop when the browser goes away, because then the next
	// send must do the same work again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Minute)
	defer cancel()
	src := &httpCheckout{
		upstream: s.upstream,
		kind:     req.Kind,
		name:     req.Name,
	}
	res, err := s.send(ctx, src, req.Branch, req.Head)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// checkout is a checkout on the sandbox that the sender can read.
type checkout interface {
	// info returns the gitHubInfo of the checkout.
	info(ctx context.Context) (gitHubInfo, error)
	// fetchURL returns the URL that git fetches the checkout from.
	fetchURL() string
	// protocol is the git protocol of fetchURL, "http" or "ssh". Git
	// operations on the checkout can use only this protocol.
	protocol() string
}

// send pushes HEAD of src to branch on GitHub. If head is not empty,
// HEAD of src must be head.
func (s *githubSender) send(ctx context.Context, src checkout, branch, head string) (gitHubSendResponse, error) {
	branch = strings.TrimSpace(branch)
	if err := checkBranchName(branch); err != nil {
		return gitHubSendResponse{}, err
	}
	info, err := src.info(ctx)
	if err != nil {
		return gitHubSendResponse{}, fmt.Errorf("read the checkout on the sandbox: %w", err)
	}
	if head != "" && info.Head != head {
		return gitHubSendResponse{}, errors.New("HEAD changed; look at the new commits and try again")
	}
	// info.Main comes from the sandbox, so it is only a first check.
	// The check against GitHub is below.
	if branch == info.Main {
		return gitHubSendResponse{}, fmt.Errorf("cannot send to the main branch %q", branch)
	}
	repo, err := s.allowedRepo(info.Remote)
	if err != nil {
		return gitHubSendResponse{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.cacheRepo(ctx, repo)
	if err != nil {
		return gitHubSendResponse{}, err
	}
	def, err := c.defaultBranch(s.gitHubURL(repo))
	if err != nil {
		return gitHubSendResponse{}, err
	}
	if protectedBranch(branch, def) {
		return gitHubSendResponse{}, fmt.Errorf("cannot send to %q: it is the default branch of %s", branch, repo)
	}
	if err := c.fetchCheckout(src, info); err != nil {
		return gitHubSendResponse{}, err
	}

	// The branch can contain amended commits, so replace the branch
	// on GitHub.
	if _, err := c.git("-c", "push.negotiate=true", "push", "--quiet", s.gitHubURL(repo), "+"+info.Head+":refs/heads/"+branch); err != nil {
		return gitHubSendResponse{}, fmt.Errorf("push to GitHub: %w", err)
	}
	return gitHubSendResponse{
		Repo:       repo,
		Branch:     branch,
		Head:       info.Head,
		CompareURL: compareURL(repo, def, branch),
	}, nil
}

// repoAllowlist is the list of GitHub repos that the laptop can push
// to and fetch from. Each entry is "owner/name", or "owner/*" for all
// the repos of owner. The sandbox names the repo of a checkout, so
// without this list it could select any repo that the user can write
// to.
type repoAllowlist []string

// parseRepoAllowlist parses a comma-separated list of entries.
func parseRepoAllowlist(s string) (repoAllowlist, error) {
	var l repoAllowlist
	for _, e := range strings.Split(s, ",") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		owner, name, ok := strings.Cut(e, "/")
		if !ok || !validRepoSegment(owner) || (name != "*" && !validRepoSegment(name)) {
			return nil, fmt.Errorf("bad GitHub repo %q in -github-repos: use owner/name or owner/*", e)
		}
		l = append(l, strings.ToLower(e))
	}
	return l, nil
}

// allows reports whether l has the GitHub repo repo, an owner/name.
func (l repoAllowlist) allows(repo string) bool {
	repo = strings.ToLower(repo)
	owner, _, _ := strings.Cut(repo, "/")
	for _, e := range l {
		if e == repo || e == owner+"/*" {
			return true
		}
	}
	return false
}

// allowedRepo returns the owner/name of the GitHub repo of the remote
// URL remote, if s.repos has it.
func (s *githubSender) allowedRepo(remote string) (string, error) {
	repo, err := gitHubRepo(remote)
	if err != nil {
		return "", err
	}
	if !s.allowlist().allows(repo) {
		where := "-github-repos"
		if s.reposDir != "" {
			where = "-github-repos, and no checkout in " + s.reposDir + " on this computer has it as a remote"
		}
		return "", fmt.Errorf("the checkout is in %s, which is not allowed: it is not in %s; clone it there, or add it to -github-repos", repo, where)
	}
	return repo, nil
}

// protectedBranch reports whether webdiff must not replace branch on
// GitHub. def is the default branch of the GitHub repo.
func protectedBranch(branch, def string) bool {
	return branch == def || branch == "main" || branch == "master"
}

// gitHubURL returns the URL of the GitHub repo repo, an owner/name.
func (s *githubSender) gitHubURL(repo string) string {
	return strings.ReplaceAll(s.urlFormat, "{repo}", repo)
}

// cacheRepo is the bare repo of the sender for one GitHub repo.
type cacheRepo struct {
	ctx context.Context
	dir string
}

// cacheRepo returns the bare repo for the GitHub repo repo, and makes
// it if it is not there. The caller must hold s.mu.
func (s *githubSender) cacheRepo(ctx context.Context, repo string) (*cacheRepo, error) {
	c := &cacheRepo{
		ctx: ctx,
		dir: filepath.Join(s.cacheDir, filepath.FromSlash(repo)+".git"),
	}
	if _, err := os.Stat(filepath.Join(c.dir, "HEAD")); err != nil {
		if err := os.MkdirAll(c.dir, 0700); err != nil {
			return nil, err
		}
		if _, err := c.git("init", "--bare", "-q"); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// git runs git in the cache repo, and returns the output with no
// trailing space. Use it only for operations on GitHub and on the cache
// repo itself: it uses the credentials of the laptop. For operations on
// the sandbox, use sandboxGit.
func (c *cacheRepo) git(args ...string) (string, error) {
	// Fail, and do not wait for a password on the terminal of the
	// client. Credential helpers continue to work.
	return c.run(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), args...)
}

// sandboxGit runs git in the cache repo for an operation on the
// sandbox, for example a fetch from src. The sandbox is not trusted,
// so git does not use the credentials of the laptop, does not follow
// redirects to other hosts, and uses only the protocol of src.
func (c *cacheRepo) sandboxGit(src checkout, args ...string) (string, error) {
	cfg := []string{
		"-c", "credential.helper=",
		"-c", "core.askPass=",
		"-c", "http.extraHeader=",
		"-c", "http.followRedirects=false",
		"-c", "protocol.allow=never",
		"-c", "protocol." + src.protocol() + ".allow=always",
	}
	return c.run(sandboxGitEnv(), append(cfg, args...)...)
}

// sandboxGitEnv returns the environment for git commands that connect
// to the sandbox.
func sandboxGitEnv() []string {
	return append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
		"GIT_SSH_COMMAND="+sshCommandLine(),
		"GIT_SSH_VARIANT=ssh",
	)
}

// defaultBranch returns the default branch of the GitHub repo at
// gitHubURL. It asks GitHub, because the sandbox is not trusted.
func (c *cacheRepo) defaultBranch(gitHubURL string) (string, error) {
	out, err := c.git("ls-remote", "--symref", gitHubURL, "HEAD")
	if err != nil {
		return "", fmt.Errorf("get the default branch from GitHub: %w", err)
	}
	for line := range strings.Lines(out) {
		ref, rest, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if b, isRef := strings.CutPrefix(ref, "ref: refs/heads/"); ok && isRef && rest == "HEAD" && b != "" {
			return b, nil
		}
	}
	return "", errors.New("GitHub did not report a default branch")
}

func (c *cacheRepo) run(env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(c.ctx, "git", append([]string{"-C", c.dir}, args...)...)
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// fetchCheckout fetches HEAD of src to refs/webdiff/head, and the main
// branch to refs/webdiff/main. The main branch lets a push to GitHub
// find the commits that GitHub already has. It returns an error if
// HEAD is not info.Head.
func (c *cacheRepo) fetchCheckout(src checkout, info gitHubInfo) error {
	fetch := []string{"fetch", "--no-tags", "--no-write-fetch-head", src.fetchURL(), "+HEAD:refs/webdiff/head"}
	if info.MainRef != "" {
		fetch = append(fetch, "+"+info.MainRef+":refs/webdiff/main")
	}
	if _, err := c.sandboxGit(src, fetch...); err != nil {
		return fmt.Errorf("fetch from the sandbox: %w", err)
	}
	head, err := c.git("rev-parse", "refs/webdiff/head")
	if err != nil {
		return err
	}
	if head != info.Head {
		return errors.New("HEAD changed during the send; look at the new commits and try again")
	}
	return nil
}

// httpCheckout is a checkout that the sandbox serves at /api/git/ and
// /api/github/info.
type httpCheckout struct {
	upstream   *url.URL
	kind, name string
}

func (h *httpCheckout) protocol() string { return "http" }

// sandboxHTTP is the HTTP client for requests to the sandbox. It does
// not follow redirects: the sandbox is not trusted, and a redirect can
// send the request to a host that only the laptop can reach.
var sandboxHTTP = &http.Client{
	Timeout: time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (h *httpCheckout) fetchURL() string {
	u := *h.upstream
	u.Path = "/api/git/" + h.kind + "/" + h.name
	return u.String()
}

func (h *httpCheckout) info(ctx context.Context) (gitHubInfo, error) {
	u := *h.upstream
	u.Path = "/api/github/info"
	u.RawQuery = url.Values{
		"kind": {h.kind},
		"name": {h.name},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return gitHubInfo{}, err
	}
	resp, err := sandboxHTTP.Do(req)
	if err != nil {
		return gitHubInfo{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return gitHubInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		// The body is not in the error, so a redirect that the
		// client did not follow cannot show content from another
		// host. The "error" field of a JSON body is text from the
		// sandbox itself.
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return gitHubInfo{}, fmt.Errorf("the sandbox answered %s: %s", resp.Status, e.Error)
		}
		return gitHubInfo{}, fmt.Errorf("the sandbox answered %s", resp.Status)
	}
	var info gitHubInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return gitHubInfo{}, err
	}
	if info.Head == "" {
		return gitHubInfo{}, errors.New("the sandbox did not report HEAD")
	}
	return info, nil
}

// checkBranchName returns an error if branch is not a valid name for a
// new branch.
func checkBranchName(branch string) error {
	if branch == "" {
		return errors.New("type a branch name")
	}
	if strings.HasPrefix(branch, "-") || branch == "HEAD" ||
		exec.Command("git", "check-ref-format", "refs/heads/"+branch).Run() != nil {
		return fmt.Errorf("%q is not a valid branch name", branch)
	}
	return nil
}

// gitHubRepo returns the owner/name of the GitHub repo of the remote
// URL remote. It accepts URLs of GitHub, for example
// "git@github.com:owner/name.git" and "https://github.com/owner/name",
// and also URLs of mirrors and proxies of GitHub that keep the
// owner/name path, for example "git://proxy.example/owner/name.git".
// It uses the last two segments of the path.
func gitHubRepo(remote string) (string, error) {
	p := remote
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		p = u.Path
	} else if i := strings.Index(remote, ":"); i > 0 && !strings.Contains(remote[:i], "/") {
		// The scp form, for example "git@github.com:owner/name.git".
		p = remote[i+1:]
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	parts := strings.Split(p, "/")
	if len(parts) < 2 || !validRepoSegment(parts[len(parts)-2]) || !validRepoSegment(parts[len(parts)-1]) {
		return "", fmt.Errorf("cannot find the GitHub repo of remote %q", remote)
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1], nil
}

var repoSegmentRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// validRepoSegment reports whether s can be the owner or the name of a
// GitHub repo. The remote URL comes from the sandbox, and the segments
// become a path in the cache directory, so "." and ".." are not valid.
func validRepoSegment(s string) bool {
	return s != "." && s != ".." && repoSegmentRE.MatchString(s)
}

// compareURL returns the GitHub page of repo that compares branch with
// the main branch.
func compareURL(repo, main, branch string) string {
	return "https://github.com/" + repo + "/compare/" + escapeRef(main) + "..." + escapeRef(branch)
}

// escapeRef escapes each segment of the branch name ref for a URL
// path, and keeps the slashes.
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return path.Join(parts...)
}
