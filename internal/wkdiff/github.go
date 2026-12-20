package wkdiff

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tomhjp/webdiff/internal/repostats"
	"github.com/tomhjp/webdiff/internal/worktree"
)

// This file is the GitHub part of "wk <name>": a name can be an issue or
// a pull request, as a number, as owner/repo#number, or as a URL.

// ghRef is an issue or a pull request. Repo is "owner/repo", or "" for
// the repo of the current directory.
type ghRef struct {
	Repo   string
	Number int
}

func (r ghRef) String() string { return r.Repo + "#" + strconv.Itoa(r.Number) }

var (
	ghURLRE   = regexp.MustCompile(`^https?://(?:www\.)?github\.com/([\w.-]+)/([\w.-]+)/(?:pull|issues)/(\d+)(?:[/?#].*)?$`)
	ghShortRE = regexp.MustCompile(`^([\w.-]+)/([\w.-]+)#(\d+)$`)
	ghNumRE   = regexp.MustCompile(`^#?(\d+)$`)
)

// parseGHRef reads an issue or a pull request from name. ok is false if
// name is not one.
func parseGHRef(name string) (ref ghRef, ok bool) {
	num := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0
		}
		return n
	}
	if m := ghURLRE.FindStringSubmatch(name); m != nil {
		ref = ghRef{
			Repo:   m[1] + "/" + strings.TrimSuffix(m[2], ".git"),
			Number: num(m[3]),
		}
	} else if m := ghShortRE.FindStringSubmatch(name); m != nil {
		ref = ghRef{
			Repo:   m[1] + "/" + m[2],
			Number: num(m[3]),
		}
	} else if m := ghNumRE.FindStringSubmatch(name); m != nil {
		ref = ghRef{
			Number: num(m[1]),
		}
	} else {
		return ghRef{}, false
	}
	return ref, ref.Number > 0
}

// remoteRepoRE gets "owner/repo" from the end of the URL of a remote, such
// as https://github.com/o/r.git, git@github.com:o/r, or
// git://rogitproxy.corp.ts.net/o/r.git.
var remoteRepoRE = regexp.MustCompile(`[/:]([\w.-]+)/([\w.-]+?)(?:\.git)?/?$`)

// githubRepo returns "owner/repo" of the default remote of repo, or "".
func githubRepo(repo string) string {
	remote, ok := repostats.DefaultRemote(repo)
	if !ok {
		return ""
	}
	out, err := exec.Command("git", "-C", repo, "remote", "get-url", remote).Output()
	if err != nil {
		return ""
	}
	m := remoteRepoRE.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// repoFinder finds the local main repo of a GitHub repo ("owner/repo"):
// the repo of the current directory, or a repo beside it, in it, or in
// the code directory, such as ~/ai/corp for tailscale/corp.
type repoFinder struct {
	here    string   // the main repo of the current directory, or ""
	hereGH  string   // the GitHub repo of here, or ""
	dirs    []string // the directories to look in, in order
	scanned map[string]string
}

func newRepoFinder(dir, root string) *repoFinder {
	f := &repoFinder{}
	var dirs []string
	if main, err := worktree.MainRepo(dir); err == nil {
		f.here, f.hereGH = main, githubRepo(main)
		dirs = append(dirs, filepath.Dir(main))
	}
	dirs = append(dirs, dir)
	if root != "" {
		dirs = append(dirs, root)
	}
	for _, d := range dirs {
		if d, err := filepath.Abs(d); err == nil && !slices.Contains(f.dirs, d) {
			f.dirs = append(f.dirs, d)
		}
	}
	return f
}

// find returns the local main repo of gh, or "".
func (f *repoFinder) find(gh string) string {
	if f.hereGH != "" && strings.EqualFold(f.hereGH, gh) {
		return f.here
	}
	if f.scanned == nil {
		f.scanned = map[string]string{}
		for _, d := range f.dirs {
			entries, _ := os.ReadDir(d)
			for _, e := range entries {
				if !e.IsDir() || e.Name() == worktree.Dir || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				p := filepath.Join(d, e.Name())
				if fi, err := os.Stat(filepath.Join(p, ".git")); err != nil || !fi.IsDir() {
					continue
				}
				if r := strings.ToLower(githubRepo(p)); r != "" {
					if _, ok := f.scanned[r]; !ok {
						f.scanned[r] = p
					}
				}
			}
		}
	}
	return f.scanned[strings.ToLower(gh)]
}

// candidates returns the GitHub repos to look for a number in, with
// their local repos: the repo of the current directory, then fallback
// (for example tailscale/corp, then tailscale/tailscale). A repo with no
// local repo is left out.
func (f *repoFinder) candidates(fallback []string) (ghs, repos []string) {
	list := fallback
	if f.hereGH != "" {
		list = append([]string{f.hereGH}, fallback...)
	}
	for _, gh := range list {
		if slices.ContainsFunc(ghs, func(s string) bool { return strings.EqualFold(s, gh) }) {
			continue
		}
		if repo := f.find(gh); repo != "" {
			ghs = append(ghs, gh)
			repos = append(repos, repo)
		}
	}
	return ghs, repos
}

// ghItem is an issue or a pull request, from gh.
type ghItem struct {
	PR    bool
	Title string
	Body  string
	State string
	// Head is the branch of a pull request.
	Head string
}

// lookupGH gets ref from GitHub with gh. It asks for a pull request and
// an issue at the same time, as the number does not tell which it is.
func lookupGH(ctx context.Context, ref ghRef) (ghItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	type result struct {
		item ghItem
		err  error
	}
	view := func(kind, fields string) <-chan result {
		ch := make(chan result, 1)
		go func() {
			cmd := exec.CommandContext(ctx, "gh", kind, "view", strconv.Itoa(ref.Number), "-R", ref.Repo, "--json", fields)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				ch <- result{err: fmt.Errorf("gh %s view %s: %v: %s", kind, ref, err, strings.TrimSpace(stderr.String()))}
				return
			}
			var v struct {
				Title       string `json:"title"`
				Body        string `json:"body"`
				State       string `json:"state"`
				HeadRefName string `json:"headRefName"`
			}
			if err := json.Unmarshal(out, &v); err != nil {
				ch <- result{err: fmt.Errorf("gh %s view %s: %v", kind, ref, err)}
				return
			}
			ch <- result{item: ghItem{
				PR:    kind == "pr",
				Title: v.Title,
				Body:  v.Body,
				State: v.State,
				Head:  v.HeadRefName,
			}}
		}()
		return ch
	}
	prc := view("pr", "title,body,state,headRefName")
	issuec := view("issue", "title,body,state")
	pr := <-prc
	if pr.err == nil && pr.item.Head != "" {
		return pr.item, nil
	}
	issue := <-issuec
	if issue.err == nil {
		return issue.item, nil
	}
	if notFound(pr.err) && notFound(issue.err) {
		return ghItem{}, errNotFound
	}
	return ghItem{}, errors.Join(pr.err, issue.err)
}

// errNotFound is the error of lookupGH if the repo has no issue or pull
// request with the number.
var errNotFound = errors.New("not found")

// notFound reports whether err from gh says that there is no such issue
// or pull request. The gh of maintner says "not found" or "is an issue,
// not a pull request"; the gh of GitHub says "Could not resolve".
func notFound(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "not found") || strings.Contains(s, "Could not resolve") || strings.Contains(s, "is an issue, not a pull request")
}

// lookupFirst looks for number in the repos at the same time, and
// returns the first repo in the list that has it, as an issue or a pull
// request.
func lookupFirst(ctx context.Context, number int, repos []string) (int, ghItem, error) {
	type result struct {
		item ghItem
		err  error
	}
	results := make([]chan result, len(repos))
	for i, r := range repos {
		results[i] = make(chan result, 1)
		go func() {
			item, err := lookupGH(ctx, ghRef{
				Repo:   r,
				Number: number,
			})
			results[i] <- result{item, err}
		}()
	}
	var errs []error
	for i, r := range repos {
		res := <-results[i]
		if res.err == nil {
			return i, res.item, nil
		}
		if !errors.Is(res.err, errNotFound) {
			errs = append(errs, fmt.Errorf("%s: %w", r, res.err))
		}
	}
	if len(repos) == 0 {
		return 0, ghItem{}, fmt.Errorf("#%d: no repo to look in (no GitHub repo here, and no fallback repo in the code directory)", number)
	}
	if len(errs) > 0 {
		return 0, ghItem{}, fmt.Errorf("#%d: %w", number, errors.Join(errs...))
	}
	return 0, ghItem{}, fmt.Errorf("#%d is not an issue or a pull request in %s", number, strings.Join(repos, " or "))
}

// prBranch returns the branch for the worktree of a pull request, after
// a Fetch of its head and of its branch. It is the branch of the pull
// request if the remote has it at the head of the pull request (a pull
// request from this repo). Else, for a pull request from a fork (or a
// deleted branch), it is review/pr-<n>, as webdiff makes, from the head
// of the pull request.
func prBranch(repo, remote string, n int, head string) (branch string, fromPR bool) {
	rev := func(ref string) string {
		out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	if head != "" && remote != "" {
		if sha := rev("refs/remotes/" + remote + "/" + head); sha != "" && sha == rev(worktree.PullRef(n)) {
			return head, false
		}
	}
	return "review/pr-" + strconv.Itoa(n), true
}

// The branch name of an issue comes from a small model: it takes about
// half a second. If it fails or is slow, the name comes from the title.
const (
	defaultLLMURL   = "http://ai.corp.ts.net"
	defaultLLMModel = "vercel-ent-zdr/anthropic/claude-haiku-5.5"
	nameTimeout     = 4 * time.Second
	maxTopicLen     = 40
)

// suggestTopic returns a topic (the part of the branch name after the
// prefix) for an issue. The second result tells where the name came
// from. WK_LLM_URL (an Anthropic Messages API) and WK_LLM_MODEL change
// the model.
func suggestTopic(ctx context.Context, title, body string) (string, string) {
	start := time.Now()
	if t, err := askTopic(ctx, title, body); err == nil {
		return t, fmt.Sprintf("from the issue, by a model, in %.1fs", time.Since(start).Seconds())
	} else if t := topicFrom(title); t != "" {
		return t, fmt.Sprintf("from the title (the model: %v)", err)
	}
	return "", ""
}

// askTopic asks a small model for a topic. The issue text is not
// trusted, so the reply is used only through topicFrom.
func askTopic(ctx context.Context, title, body string) (string, error) {
	base := os.Getenv("WK_LLM_URL")
	if base == "" {
		base = defaultLLMURL
	}
	model := os.Getenv("WK_LLM_MODEL")
	if model == "" {
		model = defaultLLMModel
	}
	if len(body) > 2000 {
		body = body[:2000]
	}
	prompt := "Suggest a short git branch name for work on this GitHub issue: 2 to 5 lowercase words joined by dashes, with no prefix and no issue number, that say what the work is. Reply with the name only.\n\n" +
		"<title>\n" + title + "\n</title>\n<description>\n" + body + "\n</description>"
	req := map[string]any{
		"model":      model,
		"max_tokens": 40,
		"messages": []any{
			map[string]any{
				"role":    "user",
				"content": prompt,
			},
		},
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, nameTimeout)
	defer cancel()
	u, err := url.JoinPath(base, "v1/messages")
	if err != nil {
		return "", err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Anthropic-Version", "2023-06-01")
	if key := os.Getenv("WK_LLM_KEY"); key != "" {
		hr.Header.Set("X-Api-Key", key)
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(data[:min(len(data), 200)])))
	}
	var reply struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", err
	}
	for _, c := range reply.Content {
		if c.Type != "text" {
			continue
		}
		line, _, _ := strings.Cut(strings.TrimSpace(c.Text), "\n")
		if t := topicFrom(line); len(t) >= 3 {
			return t, nil
		}
	}
	return "", errors.New("no usable name in the reply")
}

// topicFrom makes a topic from text: lowercase letters and digits, words
// joined by dashes, at most maxTopicLen bytes (cut at a dash).
func topicFrom(text string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(text) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		} else {
			dash = true
		}
	}
	s := b.String()
	if len(s) > maxTopicLen {
		cut := s[maxTopicLen] == '-' // the cut is at the end of a word
		s = s[:maxTopicLen]
		if i := strings.LastIndexByte(s, '-'); i > 0 && !cut {
			s = s[:i]
		}
	}
	return s
}

// The context of a branch is in the git config of the repo (not in a
// file of the checkout, so git ignores it, and "git branch -d" removes
// it with the branch):
//
//	branch.<name>.wk-issue  owner/repo#123
//	branch.<name>.wk-pr     owner/repo#456
//	branch.<name>.wk-title  the title of the issue or the pull request
//
// "wk context" prints it for an agent (see contextText). The pi extension
// and the Claude Code hook in agent-context/ run it when an agent starts.
const (
	cfgIssue = "wk-issue"
	cfgPR    = "wk-pr"
	cfgTitle = "wk-title"
)

// setBranchConfig sets branch.<branch>.<key> in repo.
func setBranchConfig(repo, branch, key, value string) error {
	out, err := exec.Command("git", "-C", repo, "config", "branch."+branch+"."+key, value).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git config: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// branchForIssue returns the branch whose wk-issue is ref, or "".
func branchForIssue(repo string, ref ghRef) string {
	out, _ := exec.Command("git", "-C", repo, "config", "--get-regexp", `^branch\..*\.`+cfgIssue+`$`).Output()
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(line, " ")
		if !ok || !strings.EqualFold(value, ref.String()) {
			continue
		}
		branch := strings.TrimSuffix(strings.TrimPrefix(key, "branch."), "."+cfgIssue)
		if exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil {
			return branch
		}
	}
	return ""
}

// Context returns the text for an agent about the branch of the checkout
// at dir: its issue and pull request. It returns "" if the branch has
// none.
func Context(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return "", nil // not a checkout, or no branch
	}
	branch := strings.TrimSpace(string(out))
	get := func(key string) string {
		out, _ := exec.Command("git", "-C", dir, "config", "--get", "branch."+branch+"."+key).Output()
		return strings.TrimSpace(string(out))
	}
	issue, pr, title := get(cfgIssue), get(cfgPR), get(cfgTitle)
	if issue == "" && pr == "" {
		return "", nil
	}
	repo := ""
	if main, err := worktree.MainRepo(dir); err == nil {
		repo = githubRepo(main)
	}
	return contextText(branch, repo, issue, pr, title), nil
}

// contextText is the text of Context. repo is "owner/repo" of the
// checkout, issue and pr are "owner/repo#n" or "".
func contextText(branch, repo, issue, pr, title string) string {
	var b strings.Builder
	short := func(ref string) string {
		r, n, ok := strings.Cut(ref, "#")
		if ok && repo != "" && strings.EqualFold(r, repo) {
			return "#" + n
		}
		return ref
	}
	link := func(ref, kind string) string {
		r, n, _ := strings.Cut(ref, "#")
		return "https://github.com/" + r + "/" + kind + "/" + n
	}
	fmt.Fprintf(&b, "The branch %s of this checkout is for ", branch)
	switch {
	case issue != "":
		fmt.Fprintf(&b, "the GitHub issue %s", issue)
		if title != "" {
			fmt.Fprintf(&b, ", %q", title)
		}
		fmt.Fprintf(&b, " (%s).", link(issue, "issues"))
		if pr != "" {
			fmt.Fprintf(&b, " Its pull request is %s.", pr)
		}
	default:
		fmt.Fprintf(&b, "the GitHub pull request %s", pr)
		if title != "" {
			fmt.Fprintf(&b, ", %q", title)
		}
		fmt.Fprintf(&b, " (%s).", link(pr, "pull"))
	}
	b.WriteString("\n")
	if issue != "" {
		r, n, _ := strings.Cut(issue, "#")
		fmt.Fprintf(&b, "Refer to the issue in commit messages as this repo does (see git log), for example \"Updates %s\", or \"Fixes %s\" for the commit that completes it. To read the issue, run: gh issue view %s -R %s\n", short(issue), short(issue), n, r)
	} else {
		r, n, _ := strings.Cut(pr, "#")
		fmt.Fprintf(&b, "To read the pull request, run: gh pr view %s -R %s\n", n, r)
	}
	return b.String()
}
