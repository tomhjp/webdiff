package wkdiff

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/tomhjp/webdiff/internal/worktree"
)

// This file is "wk <name>": it starts work on a branch (github.go has
// the part for an issue or a pull request). It makes a
// managed worktree for the branch as webdiff does (internal/worktree),
// opens a Rex session in it with the agent in the first pane and the diff
// beside it, and asks the app to show the session. It does not need
// webdiff: webdiff finds the new worktree with its next scan.
//
// It is for Rex on iOS now: wk runs on the sandbox, and the app switches
// to the session only with Remote Control on. A version for the Mac will
// run on the Mac.

// WorkConfig is the config of Work.
type WorkConfig struct {
	// Name is what to work on: an issue or a pull request (a number,
	// owner/repo#number, or a URL), a topic (letters, digits, and
	// dashes), which is the branch Prefix+Name, or a branch name with a
	// slash.
	Name string
	// Dir is a directory in the repo or managed worktree to start from.
	Dir string
	// Prefix is the prefix of the branch of a topic, for example
	// "tomhjp/".
	Prefix string
	// Agent is the shell command of the agent in the first pane, for
	// example "pi".
	Agent string
	// Client is the Rex app to switch to the session. If it is "", it
	// is the app that owns the pane of wk (REX_BLOCK).
	Client string
	// AskRepos are the names that start a session to ask questions in a
	// repo of the code directory, and the directory of each: for example
	// "corp" to "corp", and "oss" to "tailscale". See askWork.
	AskRepos map[string]string
	// Repos are the GitHub repos ("owner/repo") to use, in order, if
	// there is no repo here, or the repo here does not have the issue or
	// pull request of a number.
	Repos []string
	// Root is the code directory, where wk also looks for the local repo
	// of a GitHub repo.
	Root string
	// Switch asks the app to show the session. If it is false, the
	// caller does it (the wk_work action).
	Switch bool
	// Bin is the wk binary that the diff pane runs.
	Bin string
	// Out gets the messages for the user.
	Out io.Writer
}

// topicRE matches a topic: the part of a branch name after the prefix.
var topicRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

// WorkBranch returns the branch for name: prefix+name for a topic, and
// name itself if it has a slash.
func WorkBranch(name, prefix string) (string, error) {
	switch {
	case strings.Contains(name, "/"):
		if strings.HasPrefix(name, "-") || exec.Command("git", "check-ref-format", "refs/heads/"+name).Run() != nil {
			return "", fmt.Errorf("%q is not a branch name", name)
		}
		return name, nil
	case topicRE.MatchString(name):
		return prefix + name, nil
	default:
		return "", fmt.Errorf("%q is not a topic (letters, digits, and dashes) or a branch with a slash", name)
	}
}

// work is the managed worktree of a branch.
type work struct {
	Branch  string
	Path    string // the directory of the worktree
	Slug    string // "<repo>-<leaf>"
	Session string // the name of the Rex session
	// Ask is a session to ask questions in a main repo: always a new
	// session (number N), with no diff pane.
	Ask bool
	N   int
}

// ensureWorktree makes the managed worktree of branch in repo (a main
// repo), as webdiff does: at <root>/wt/<repo>/<leaf>, where
// <root>/<repo> is repo. add has the options of worktree.Add other than
// Src, Path, and Branch. If the worktree is there already, it is used as
// it is.
func ensureWorktree(repo, branch, prefix string, add worktree.AddOptions, out io.Writer) (work, error) {
	leaf := worktree.Leaf(branch, prefix)
	if leaf == "" {
		return work{}, fmt.Errorf("branch %q has no usable characters for a directory", branch)
	}
	wtRoot := filepath.Join(filepath.Dir(repo), worktree.Dir)
	name := filepath.Base(repo)
	w := work{
		Branch: branch,
		Path:   filepath.Join(wtRoot, name, leaf),
		Slug:   name + "-" + leaf,
	}
	w.Session = worktree.SessionName(w.Slug)
	if _, err := os.Stat(w.Path); err == nil {
		fmt.Fprintf(out, "worktree: %s (there already)\n", w.Path)
		return w, nil
	}
	// Slugs flatten two path segments, so two paths can have the same
	// slug. Webdiff refuses that too.
	others, _ := filepath.Glob(filepath.Join(wtRoot, "*", "*"))
	for _, p := range others {
		if filepath.Base(filepath.Dir(p))+"-"+filepath.Base(p) == w.Slug {
			return work{}, fmt.Errorf("the worktree slug %s is taken by %s", w.Slug, p)
		}
	}
	add.Src, add.Path, add.Branch = repo, w.Path, branch
	if err := worktree.Add(add); err != nil {
		return work{}, err
	}
	fmt.Fprintf(out, "worktree: %s\n", w.Path)
	return w, nil
}

// branchWorktree makes the worktree for a topic or a branch name: a new
// branch from the latest main of the remote, or the branch if it is
// there already (local or on the remote).
func branchWorktree(dir string, cfg WorkConfig, out io.Writer) (work, error) {
	branch, err := WorkBranch(cfg.Name, cfg.Prefix)
	if err != nil {
		return work{}, err
	}
	repo, err := worktree.MainRepo(dir)
	if err != nil {
		// No repo here: the first fallback repo.
		_, repos := newRepoFinder(dir, cfg.Root).candidates(cfg.Repos)
		if len(repos) == 0 {
			return work{}, fmt.Errorf("%v, and no fallback repo (%s) is in the code directory", err, strings.Join(cfg.Repos, ", "))
		}
		repo = repos[0]
		fmt.Fprintf(out, "repo:     %s (no repo here)\n", repo)
	}
	fmt.Fprintf(out, "branch:   %s\n", branch)
	return ensureWorktree(repo, branch, cfg.Prefix, worktree.AddOptions{
		FromMain: true,
	}, out)
}

// ghWorktree makes the worktree for an issue or a pull request, and
// records it in the context of the branch (see Context).
//
//   - A pull request: its branch, or review/pr-<n> for a pull request
//     from a fork (see prBranch).
//   - An issue: the branch that has the issue in its context, if there
//     is one. Else a new branch from the latest main of the remote, with
//     a name from the issue (see suggestTopic).
func ghWorktree(ctx context.Context, dir string, ref ghRef, cfg WorkConfig, out io.Writer) (work, error) {
	finder := newRepoFinder(dir, cfg.Root)
	var (
		repo string
		item ghItem
		err  error
	)
	if ref.Repo != "" {
		if repo = finder.find(ref.Repo); repo == "" {
			return work{}, fmt.Errorf("no repo in %s has the remote %s", strings.Join(finder.dirs, ", "), ref.Repo)
		}
		if item, err = lookupGH(ctx, ref); err != nil {
			return work{}, err
		}
	} else {
		// A number: the repo here, then the fallback repos.
		ghs, repos := finder.candidates(cfg.Repos)
		var i int
		if i, item, err = lookupFirst(ctx, ref.Number, ghs); err != nil {
			return work{}, err
		}
		ref.Repo, repo = ghs[i], repos[i]
	}
	kind := "issue"
	if item.PR {
		kind = "pull request"
	}
	fmt.Fprintf(out, "%s %s: %s (%s)\n", kind, ref, item.Title, strings.ToLower(item.State))

	var (
		branch string
		add    worktree.AddOptions
		key    string // the context key of ref
	)
	if item.PR {
		key = cfgPR
		remote, err := worktree.Fetch(repo, worktree.FetchOptions{
			Branch: item.Head,
			PR:     ref.Number,
		})
		if err != nil {
			return work{}, err
		}
		var fromPR bool
		branch, fromPR = prBranch(repo, remote, ref.Number, item.Head)
		add.Fetched = true
		if fromPR {
			add.PR = ref.Number
			fmt.Fprintf(out, "branch:   %s (the head of the pull request; its branch %s is not in %s)\n", branch, item.Head, remote)
		} else {
			fmt.Fprintf(out, "branch:   %s\n", branch)
		}
	} else if branch = branchForIssue(repo, ref); branch != "" {
		key = cfgIssue
		add.FromMain = true
		fmt.Fprintf(out, "branch:   %s (for this issue already)\n", branch)
	} else {
		key = cfgIssue
		// Fetch main while the model makes the name.
		fetched := make(chan error, 1)
		go func() {
			_, err := worktree.Fetch(repo, worktree.FetchOptions{})
			fetched <- err
		}()
		topic, how := suggestTopic(ctx, item.Title, item.Body)
		if topic == "" {
			topic = "issue-" + strconv.Itoa(ref.Number)
			how = "from the number"
		}
		branch = freeBranch(repo, cfg.Prefix, topic)
		fmt.Fprintf(out, "branch:   %s (new, %s)\n", branch, how)
		if err := <-fetched; err != nil {
			return work{}, err
		}
		add.FromMain, add.Fetched = true, true
	}
	w, err := ensureWorktree(repo, branch, cfg.Prefix, add, out)
	if err != nil {
		return work{}, err
	}
	if err := setBranchConfig(repo, branch, key, ref.String()); err != nil {
		return work{}, err
	}
	if item.Title != "" {
		if err := setBranchConfig(repo, branch, cfgTitle, item.Title); err != nil {
			return work{}, err
		}
	}
	return w, nil
}

// freeBranch returns prefix+topic, or with "-2", "-3", ... after it if a
// branch or a worktree directory has that name.
func freeBranch(repo, prefix, topic string) string {
	taken := func(branch string) bool {
		if exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil {
			return true
		}
		out, _ := exec.Command("git", "-C", repo, "for-each-ref", "--count=1", "refs/remotes/*/"+branch).Output()
		if len(bytes.TrimSpace(out)) > 0 {
			return true
		}
		_, err := os.Stat(filepath.Join(filepath.Dir(repo), worktree.Dir, filepath.Base(repo), worktree.Leaf(branch, prefix)))
		return err == nil
	}
	branch := prefix + topic
	for i := 2; taken(branch); i++ {
		branch = prefix + topic + "-" + strconv.Itoa(i)
	}
	return branch
}

// askWork returns the work of a session to ask questions, with no
// worktree and no diff pane, if cfg.Name asks for one (ok is false
// else): no name, for the main repo of dir (or the first fallback repo),
// or a name of cfg.AskRepos, for that repo in the code directory. The
// session is always a new one: the first free number of the main repo's
// agent sessions (<repo>-wd, <repo>-wd2, ...), as webdiff numbers them.
func askWork(ctx context.Context, rc *rexClient, dir string, cfg WorkConfig, out io.Writer) (w work, ok bool, err error) {
	var repo string
	switch name := strings.TrimSpace(cfg.Name); {
	case name == "":
		if repo, err = worktree.MainRepo(dir); err != nil {
			_, repos := newRepoFinder(dir, cfg.Root).candidates(cfg.Repos)
			if len(repos) == 0 {
				return work{}, true, fmt.Errorf("%v, and no fallback repo (%s) is in the code directory", err, strings.Join(cfg.Repos, ", "))
			}
			repo = repos[0]
		}
	case cfg.AskRepos[name] != "":
		repo = filepath.Join(cfg.Root, cfg.AskRepos[name])
		if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
			return work{}, true, fmt.Errorf("%s: %s is not a repo", name, repo)
		}
	default:
		return work{}, false, nil
	}
	slug := filepath.Base(repo)
	w = work{
		Path: repo,
		Slug: slug,
		Ask:  true,
	}
	var reply struct {
		Sessions []struct {
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := rc.call(ctx, "session.list", struct{}{}, &reply); err != nil {
		return work{}, true, err
	}
	taken := map[string]bool{}
	for _, s := range reply.Sessions {
		taken[s.Label] = true
	}
	for n := 1; n <= worktree.MaxSessions; n++ {
		if name := worktree.NumberedSessionName(slug, n); !taken[name] {
			w.Session, w.N = name, n
			break
		}
	}
	if w.Session == "" {
		return work{}, true, fmt.Errorf("%s has %d agent sessions already", slug, worktree.MaxSessions)
	}
	fmt.Fprintf(out, "repo:     %s (to ask questions: no worktree, no diff)\n", repo)
	return w, true, nil
}

// WorkResult is what Work made or found.
type WorkResult struct {
	Branch    string `json:"branch"`
	Path      string `json:"path"`
	Session   string `json:"session"`
	SessionID string `json:"session_id"`
}

// Work starts work on cfg.Name. See WorkConfig.
func Work(ctx context.Context, cfg WorkConfig) (WorkResult, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return WorkResult{}, err
	}
	out := cfg.Out
	if out == nil {
		out = io.Discard
	}
	rc := &rexClient{
		bin: rexBin(),
	}
	wt, ask, err := askWork(ctx, rc, dir, cfg, out)
	if err != nil {
		return WorkResult{}, err
	}
	if !ask {
		if ref, ok := parseGHRef(cfg.Name); ok {
			wt, err = ghWorktree(ctx, dir, ref, cfg, out)
		} else {
			wt, err = branchWorktree(dir, cfg, out)
		}
		if err != nil {
			return WorkResult{}, err
		}
	}
	res := WorkResult{
		Branch:  wt.Branch,
		Path:    wt.Path,
		Session: wt.Session,
	}

	clientID := cfg.Client
	if clientID == "" {
		clientID = blockOwner(ctx, rc, os.Getenv("REX_BLOCK"))
	}
	var app *appRef
	if clientID != "" {
		app = rc.newAppRef(ctx, clientID)
	}

	if !wt.Ask {
		res.SessionID, err = findSession(ctx, rc, wt.Session)
		if err != nil {
			return res, err
		}
	}
	if res.SessionID != "" {
		fmt.Fprintf(out, "session:  %s (open already)\n", wt.Session)
	} else {
		res.SessionID, err = openWorkSession(ctx, rc, cfg, wt, clientID, app)
		if err != nil {
			return res, err
		}
		fmt.Fprintf(out, "session:  %s\n", wt.Session)
	}
	if !cfg.Switch {
		return res, nil
	}
	if app == nil {
		fmt.Fprintf(out, "Not in a Rex app: open the session %s yourself.\n", wt.Session)
		return res, nil
	}
	sc := &rexClient{
		bin:     rc.bin,
		session: res.SessionID,
	}
	err = sc.perform(ctx, app, "session.select", map[string]any{
		"session_id": res.SessionID,
	}, "")
	if err != nil {
		// Without Remote Control the app refuses. The wk_work action
		// does not need it.
		fmt.Fprintf(out, "The app did not switch to the session (Remote Control is off?): %v\n", err)
	}
	return res, nil
}

// openWorkSession opens the Rex session of wt: the agent in the first
// pane, and (unless wt.Ask) the diff in a pane beside it that does not
// take the focus. It returns the ID of the session.
func openWorkSession(ctx context.Context, rc *rexClient, cfg WorkConfig, wt work, clientID string, app *appRef) (string, error) {
	agent := strings.TrimSpace(cfg.Agent)
	if agent == "" {
		agent = "pi"
	}
	agentName := strings.Fields(agent)[0]
	// Webdiff knows the agent from the label of its block, and shows
	// the window label as the row of the session (cmd/webdiff,
	// sessionLabel). After the agent stops, a login shell stays in the
	// pane.
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "bash"
	}
	// The window label is webdiff's sessionLabel: "pi · ~/ai/corp", or
	// "pi #2 · ~/ai/corp" for session 2.
	label := agentName
	if wt.N > 1 {
		label += fmt.Sprintf(" #%d", wt.N)
	}
	label += " · " + tildePath(wt.Path)
	var created struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	err := rc.call(ctx, "session.create", map[string]any{
		"label": wt.Session,
		"initial_windows": []any{
			map[string]any{
				"window_label": label,
				"layout": map[string]any{
					"block": map[string]any{
						"flavor": "com.superlogical.terminal.shell",
						"label":  agentName,
						"options": map[string]any{
							"shell":   "none",
							"command": []string{shell, "-lc", agent + "; exec " + shellQuote(shell) + " -l"},
							"cwd":     wt.Path,
						},
					},
				},
			},
		},
	}, &created)
	if err != nil {
		return "", err
	}
	if len(created.InitialWindows) == 0 || len(created.InitialWindows[0].BlockIDs) == 0 {
		return "", fmt.Errorf("rex: session.create returned no block")
	}
	agentBlock := created.InitialWindows[0].BlockIDs[0]
	if wt.Ask {
		return created.SessionID, nil
	}

	// The diff, as the wk_diff action opens it: the navigator for iOS,
	// and the full-screen view for other apps.
	argv := []string{cfg.Bin, "nav", "-background", "-agent", agentBlock}
	if app != nil && app.platform != "" && app.platform != "ios" {
		argv = []string{cfg.Bin, "diff", "-tui", "-agent", agentBlock}
	}
	if clientID != "" {
		argv = append(argv, "-client", clientID)
	}
	sc := &rexClient{
		bin:     rc.bin,
		session: created.SessionID,
		block:   agentBlock,
	}
	if _, err := sc.split(ctx, diffPaneLabel, wt.Path, argv, false, 0.5, false); err != nil {
		return created.SessionID, fmt.Errorf("open the diff pane: %w", err)
	}
	return created.SessionID, nil
}

// diffPaneLabel is the label of the diff pane. The wk_diff action finds
// the pane by it (cmd/wk/wk.lua).
const diffPaneLabel = "wk-diff"

// findSession returns the ID of the session with label, or "".
func findSession(ctx context.Context, rc *rexClient, label string) (string, error) {
	var reply struct {
		Sessions []struct {
			ID    string `json:"session_id"`
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := rc.call(ctx, "session.list", struct{}{}, &reply); err != nil {
		return "", err
	}
	for _, s := range reply.Sessions {
		if s.Label == label {
			return s.ID, nil
		}
	}
	return "", nil
}

// blockOwner returns the app that owns block: the app that the user last
// typed into the pane from. It returns "" if it is not known.
func blockOwner(ctx context.Context, rc *rexClient, block string) string {
	if block == "" {
		return ""
	}
	out, err := rc.run(ctx, "block", "inspect", block, "--json")
	if err != nil {
		return ""
	}
	var r struct {
		Block struct {
			Owner string `json:"owner"`
		} `json:"block"`
	}
	if json.Unmarshal(out, &r) != nil {
		return ""
	}
	return r.Block.Owner
}

// rexBin returns the rex binary, as newRexClient finds it.
func rexBin() string {
	if d := os.Getenv("REX_BIN_DIR"); d != "" {
		return d + "/rex"
	}
	return "rex"
}

// tildePath returns p with the home directory as "~".
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return p
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
