package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tomhjp/webdiff/internal/gitindex"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// webURL is the base URL of the web UI of wdd, from -web-url, with no
// slash at the end, or "". The agent API puts it before the path of a
// page in its replies, so that an agent can give the user a link.
var webURL string

// rootDir is the directory the server was started in. All requests resolve
// repo paths relative to this.
var rootDir string

// defaultBranchPrefix is prepopulated when the user creates a worktree. It is
// also hidden from branch names on the home page and from managed worktree
// directory names.
var defaultBranchPrefix string

// onMainRepos holds the names of the repos under rootDir that are
// developed directly on main, set from -develop-on-main. The home page
// shows them above the repos section, with their branch and diff stats.
// Work in all other repos happens in worktrees, so the home page shows
// those repos only with buttons to start a worktree or an agent, and
// their agent sessions (see writeRepoActionsGroup).
var onMainRepos = map[string]bool{}

// agentCmd is the full shell command spawned in each repo's agent pane
// (e.g. "claude" or "opencode --foo --bar"); set from the -agent flag in
// main. agentName is the first whitespace-separated token, used for the
// header button label, status messages, and matched against the
// foreground process for readiness detection. Both are the *default*
// — a session started from the UI can pick any knownAgents entry.
var (
	agentCmd  = "claude"
	agentName = "claude"
)

// knownAgents are the agents selectable per session from the UI, keyed
// by the id that travels in `?agent=`. Doubling as the allowlist for
// that parameter is the point: the value reaches `bash -lc`, so a
// request can only ever name a command that appears here.
var knownAgents = map[string]string{
	"claude": "claude",
	"pi":     "pi",
}

// resolveAgent maps an `?agent=` id to the command to spawn and the
// name the process will have. Anything unknown — including "" —
// falls back to the -agent flag's value, so a hand-edited URL degrades
// to the default rather than erroring.
func resolveAgent(id string) (name, cmd string) {
	if c, ok := knownAgents[id]; ok {
		return id, c
	}
	return agentName, agentCmd
}

// agentChoices lists the ids offered in the UI's agent drop-downs,
// sorted for a stable order. agentName is included even when -agent
// named something outside knownAgents, so the running default is
// always selectable.
func agentChoices() []string {
	ids := make([]string, 0, len(knownAgents)+1)
	for id := range knownAgents {
		ids = append(ids, id)
	}
	if _, ok := knownAgents[agentName]; !ok {
		ids = append(ids, agentName)
	}
	slices.Sort(ids)
	return ids
}

// cacheRoot is the top-level webdiff cache directory (e.g.
// ~/.cache/webdiff), holding only things webdiff can rebuild: per-repo
// warm git index/object caches, pane attachments, session archives.
//
// worktreesRoot is deliberately *not* under it — managed worktrees hold
// real uncommitted work, so they live at `<rootDir>/wt/<repo>/<leaf>`,
// next to the repos they belong to. That nesting inside rootDir means
// any code classifying a path by root prefix has to test worktreesRoot
// first; see worktreeSlug.
var (
	cacheRoot       string
	repoCacheRoot   string
	worktreesRoot   string
	attachmentsRoot string
	indexCache      *gitindex.Cache
	statsManager    *repostats.Manager
)

// isGitRepo reports whether dir contains a .git entry (file or directory).
func isGitRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// repoRef names one diffable target — either a regular repo under
// rootDir or a managed worktree under worktreesRoot. The two are
// disjoint URL namespaces (/repos/<name>/, /worktrees/<name>/) so the
// kind field doubles as the URL's first segment.
type repoRef struct {
	abs  string // absolute filesystem path
	kind string // "repos" or "worktrees"
	name string // URL slug: see worktreeSlug
	url  string // canonical URL with trailing slash, e.g. "/repos/foo/"
}

// resolveRepoRef parses a URL path like "/repos/foo/" or
// "/worktrees/foo-bar/" and resolves it to a repoRef. The caller must
// have already stripped any handler-specific prefix (e.g. "/stream",
// "/agent") so the remaining path starts with the kind segment. Returns
// ok=false for unknown kinds, missing names, traversal attempts, or
// non-existent dirs.
func resolveRepoRef(urlPath string) (repoRef, bool) {
	trimmed := strings.Trim(urlPath, "/")
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return repoRef{}, false
	}
	if len(parts) == 3 && parts[2] != "" {
		return repoRef{}, false
	}
	kind, name := parts[0], parts[1]
	if strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\") {
		return repoRef{}, false
	}
	var abs string
	if statsManager != nil {
		if target, found := statsManager.Lookup(repostats.Kind(kind), name); found {
			abs = target.Path
			return repoRef{abs: abs, kind: kind, name: name, url: "/" + kind + "/" + name + "/"}, true
		}
	}
	switch kind {
	case "repos":
		baseAbs, err := filepath.Abs(rootDir)
		if err != nil {
			return repoRef{}, false
		}
		abs = filepath.Join(baseAbs, name)
		if abs != filepath.Clean(abs) || filepath.Dir(abs) != baseAbs {
			return repoRef{}, false
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return repoRef{}, false
		}
		// Without this, worktreesRoot ("<rootDir>/wt") would itself be
		// addressable as /repos/wt/.
		if !isGitRepo(abs) {
			return repoRef{}, false
		}
	case "worktrees":
		// Match the requested slug against what's on disk rather than
		// joining it onto worktreesRoot — the slug flattens two path
		// segments, so it can't be turned back into a path directly.
		// No isGitRepo check: a worktree whose gitfile is dangling still
		// has to resolve so the home page's remove button can reach it.
		for _, p := range managedWorktreePaths() {
			if worktreeSlug(p) == name {
				abs = p
				break
			}
		}
		if abs == "" {
			return repoRef{}, false
		}
	default:
		return repoRef{}, false
	}
	return repoRef{abs: abs, kind: kind, name: name, url: "/" + kind + "/" + name + "/"}, true
}

func indexKey(repo string) string {
	kind := "repos"
	if root, err := filepath.Abs(worktreesRoot); err == nil {
		if rel, relErr := filepath.Rel(root, repo); relErr == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			kind = "worktrees"
		}
	}
	return kind + "-" + worktreeSlug(repo)
}

// branchBase returns the merge-base SHA between HEAD and the main
// branch ("main" or "master"). It tries the refs from repostats.MainRefs
// in order, so <remote>/main (remote resolved via defaultRemote, so
// repos whose sole remote is "ro" rather than "origin" work) comes
// before a local "main" branch, which is often stale relative to the
// remote and would otherwise inflate the diff with hundreds of upstream
// commits. Falls back to "HEAD" when no candidate resolves, giving the
// original working-copy-only behaviour.
func branchBase(repo string) (sha, label string) {
	remote, _ := defaultRemote(repo)
	for _, ref := range repostats.MainRefs(remote) {
		out, err := exec.Command("git", "-C", repo, "merge-base", "HEAD", ref).Output()
		if err == nil {
			if s := strings.TrimSpace(string(out)); s != "" {
				return s, ref[strings.LastIndex(ref, "/")+1:]
			}
		}
	}
	return "HEAD", ""
}

// currentBranch returns the current git branch name for repo.
func currentBranch(repo string) string {
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// changedFiles returns the list of files changed since base.
func changedFiles(env []string, repo, base string) []string {
	cmd := exec.Command("git", "diff", "--cached", "--name-only", base)
	cmd.Env = env
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// canonicalDiff returns the lines of the diff of file, from the
// `git diff --no-color` output. The comments of the diff page use its
// line numbers. It returns nil if there is no diff.
func canonicalDiff(env []string, repo, base, file string, fullContext bool) []diffLine {
	args := []string{"diff", "--cached", "--no-color"}
	if fullContext {
		args = append(args, "-U99999")
	}
	args = append(args, base, "--", file)
	cmd := exec.Command("git", args...)
	cmd.Env = env
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	return parseCanonical(out)
}

// diffLine is one source line of a unified diff: an add (`+`), a del
// (`-`), or a context line (` `). text is the line content with its
// leading kind byte stripped. oldLine / newLine are 1-based; only the
// applicable side is set (add has newLine only, del has oldLine only).
type diffLine struct {
	kind    byte
	oldLine int
	newLine int
	text    string
}

var hunkHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseCanonical walks a `git diff --no-color` body and emits one
// diffLine per source line, tracking 1-based old/new line numbers via
// the @@ hunk headers. File headers (`diff --git`, `index`, `---`,
// `+++`, `Binary files differ`) sit before the first @@ and are
// skipped; `\ No newline at end of file` markers are skipped too.
func parseCanonical(raw []byte) []diffLine {
	out := make([]diffLine, 0, 64)
	var oldL, newL int
	inBody := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "@@ ") {
			if m := hunkHeaderRE.FindStringSubmatch(line); m != nil {
				oldL, _ = strconv.Atoi(m[1])
				newL, _ = strconv.Atoi(m[2])
				inBody = true
			}
			continue
		}
		if !inBody || line == "" || strings.HasPrefix(line, `\`) {
			continue
		}
		kind := line[0]
		text := ""
		if len(line) > 1 {
			text = line[1:]
		}
		switch kind {
		case ' ':
			out = append(out, diffLine{kind: ' ', oldLine: oldL, newLine: newL, text: text})
			oldL++
			newL++
		case '+':
			out = append(out, diffLine{kind: '+', newLine: newL, text: text})
			newL++
		case '-':
			out = append(out, diffLine{kind: '-', oldLine: oldL, text: text})
			oldL++
		}
	}
	return out
}

// htmlTagRE strips HTML tags so we can read the visible text of a single
// rendered line (for blank-detection and heading extraction).
var htmlTagRE = regexp.MustCompile(`<[^>]+>`)

// htmlText returns the visible text of an HTML fragment with entities
// decoded — &nbsp; collapses to a regular space so callers can treat it
// uniformly.
func htmlText(s string) string {
	return strings.ReplaceAll(html.UnescapeString(htmlTagRE.ReplaceAllString(s, "")), "\u00a0", " ")
}

// tildePath abbreviates the user's home directory to "~" for display.
// Paths are only ever shown, never fed back to the server, so the lossy
// form is fine.
func tildePath(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return dir
}

// worktreeEntry describes one managed worktree as rendered on the home
// page. Repo is the parent repo's basename for display (e.g. "webdiff")
// — purely informational, not used for resolution. Broken means we
// couldn't talk to git for it; the entry is still listed so it can be
// removed via the worktree's own diff page.
type worktreeEntry struct {
	Name   string
	Path   string
	Repo   string
	Broken bool
}

// worktreeSlug maps a checkout's absolute path to the identity webdiff
// uses everywhere a single safe token is needed: the URL slug in
// /worktrees/<slug>/, the `<slug>-wd` Rex session name, and the diff
// cache dir. Managed worktrees live two levels down, at
// `<worktreesRoot>/<repo>/<leaf>`, and flatten to "<repo>-<leaf>";
// anything else — a plain repo, or a path that isn't exactly two levels
// under worktreesRoot — is just its basename.
//
// Flattening rather than nesting the slug keeps the name of a
// CheckoutRef one token, so the pages of wdd (/file/, /stream/) have a
// two-segment "<kind>/<name>" URL shape. It isn't injective
// ("corp/fix-x" and "corp-fix/x" both give "corp-fix-x"), so
// handleWorktreeCreate rejects a slug that's already taken.
//
// The depth check has to be exact, not a prefix test: repoSessionName
// feeds this paths that may be stale or arbitrary.
// worktreesRoot is inside rootDir, so it must be tested first.
func worktreeSlug(abs string) string {
	abs = filepath.Clean(abs)
	base := filepath.Base(abs)
	if worktreesRoot == "" {
		return base
	}
	root, err := filepath.Abs(worktreesRoot)
	if err != nil {
		return base
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return base
	}
	parent, leaf, ok := strings.Cut(rel, string(filepath.Separator))
	if !ok || parent == "" || leaf == "" || strings.ContainsRune(leaf, filepath.Separator) {
		return base
	}
	if parent == "." || parent == ".." || strings.HasPrefix(leaf, ".") {
		return base
	}
	return parent + "-" + leaf
}

// managedWorktreePaths returns the absolute path of every managed
// worktree, sorted, by scanning `<worktreesRoot>/*/*`. Forks nothing, so
// it's cheap enough to call per request from resolveRepoRef; deciding
// whether an entry is a *healthy* worktree costs a git call and is left
// to listManagedWorktrees.
func managedWorktreePaths() []string {
	if worktreesRoot == "" {
		return nil
	}
	repos, err := os.ReadDir(worktreesRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, repo := range repos {
		if !repo.IsDir() || strings.HasPrefix(repo.Name(), ".") {
			continue
		}
		parent := filepath.Join(worktreesRoot, repo.Name())
		leaves, err := os.ReadDir(parent)
		if err != nil {
			continue
		}
		for _, leaf := range leaves {
			if !leaf.IsDir() || strings.HasPrefix(leaf.Name(), ".") {
				continue
			}
			out = append(out, filepath.Join(parent, leaf.Name()))
		}
	}
	slices.Sort(out)
	return out
}

// allManagedRefs returns a repoRef for every repo and worktree webdiff
// manages, for callers that need to search by something other than the
// URL slug (a Rex session name, typically).
func allManagedRefs() []repoRef {
	var out []repoRef
	if entries, err := os.ReadDir(rootDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			abs := filepath.Join(rootDir, e.Name())
			if !isGitRepo(abs) {
				continue
			}
			out = append(out, repoRef{
				abs:  abs,
				kind: "repos",
				name: e.Name(),
				url:  "/repos/" + e.Name() + "/",
			})
		}
	}
	for _, p := range managedWorktreePaths() {
		slug := worktreeSlug(p)
		out = append(out, repoRef{
			abs:  p,
			kind: "worktrees",
			name: slug,
			url:  "/worktrees/" + slug + "/",
		})
	}
	return out
}

// listManagedWorktrees returns one entry per managed worktree, sorted by
// path. Healthy worktrees have a parent repo we can name; broken ones
// fall back to "" and render greyed out on the home page.
func listManagedWorktrees() []worktreeEntry {
	var out []worktreeEntry
	for _, path := range managedWorktreePaths() {
		repo, ok := worktreeParentRepo(path)
		out = append(out, worktreeEntry{
			Name:   worktreeSlug(path),
			Path:   path,
			Repo:   repo,
			Broken: !ok,
		})
	}
	return out
}

// worktreeParentRepo returns the basename of the repo a worktree
// belongs to, derived from `git rev-parse --git-common-dir`. That
// command prints the absolute path to the parent repo's .git
// directory; its parent is the repo's top-level. ok=false means git
// couldn't make sense of the directory — typically because the parent
// repo has been deleted, leaving the worktree's gitfile dangling.
func worktreeParentRepo(wtPath string) (string, bool) {
	out, err := exec.Command("git", "-C", wtPath, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return "", false
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return "", false
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(wtPath, common)
	}
	// --git-common-dir points at <parentRepo>/.git; the parent of that
	// is the repo's top-level dir whose basename we want to display.
	return filepath.Base(filepath.Dir(common)), true
}

func main() {
	agentFlag := flag.String("agent", "claude", "agent command spawned in each repo's agent session; the first whitespace-separated token is used as the display name")
	rexSocketFlag := flag.String("rex-socket", defaultRexSocket(), "Unix socket of the Rex server")
	branchPrefixFlag := flag.String("branch-prefix", "", "default branch prefix to prepopulate when creating worktrees and hide on the home page")
	onMainFlag := flag.String("develop-on-main", "", "comma-separated repos under the root that are developed directly on main; the home page shows them above the repos section with their branch and diff stats, and shows the other repos with buttons to start a worktree or an agent")
	sandboxAPIPortFlag := flag.String("sandbox-api-port", "", "port of the sandbox service for wdd (docs/split/README.md) on the Tailscale IPs of the node; needs -hub-nodes; empty turns it off")
	hubNodesFlag := flag.String("hub-nodes", "", "comma-separated stable node IDs of the wdd nodes that can use the sandbox service")
	sandboxAPIListenFlag := flag.String("sandbox-api-listen", "", "loopback address (e.g. 127.0.0.1:9419) of the sandbox service with no identity check, for wdd on the same node or for development; empty turns it off")
	agentSocketFlag := flag.String("agent-socket", "", "Unix socket of the agent API (review comments, worktrees, history text) for the agents on the sandbox; empty is <cache dir>/webdiff/agent.sock, and \"off\" turns it off")
	webURLFlag := flag.String("web-url", "", "base URL of the web UI of wdd (for example https://wdd.example.ts.net); the agent API adds it to the paths of the pages in its replies")
	pullFlag := flag.Bool("pull", true, "pull the repos under the root each day (see pull.go); turn it off for a second webdiff on the same root")
	flag.Parse()
	args := flag.Args()

	if len(args) > 0 && args[0] == "palette" {
		if err := runPalette(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q: webdiff has no web UI now; wdd serves it (docs/split/README.md)\n", args)
		os.Exit(2)
	}
	if *sandboxAPIPortFlag == "" && *sandboxAPIListenFlag == "" {
		fmt.Fprintln(os.Stderr, "set -sandbox-api-port or -sandbox-api-listen")
		os.Exit(2)
	}

	defaultBranchPrefix = strings.TrimSpace(*branchPrefixFlag)
	for _, name := range strings.Split(*onMainFlag, ",") {
		if name = strings.TrimSpace(name); name != "" {
			onMainRepos[name] = true
		}
	}
	webURL = strings.TrimSuffix(strings.TrimSpace(*webURLFlag), "/")

	agentCmd = strings.TrimSpace(*agentFlag)
	if agentCmd == "" {
		agentCmd = "claude"
	}
	if i := strings.IndexAny(agentCmd, " \t"); i > 0 {
		agentName = agentCmd[:i]
	} else {
		agentName = agentCmd
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot determine working directory:", err)
		os.Exit(1)
	}
	rootDir = wd
	if isGitRepo(rootDir) {
		fmt.Fprintln(os.Stderr, "webdiff must be run from a directory containing git repos, not from inside a git repo itself")
		os.Exit(1)
	}

	if ucd, err := os.UserCacheDir(); err == nil {
		cacheRoot = filepath.Join(ucd, "webdiff")
	} else {
		cacheRoot = filepath.Join(os.TempDir(), "webdiff-cache")
	}
	repoCacheRoot = filepath.Join(cacheRoot, "repos")
	indexCache = gitindex.New(repoCacheRoot)
	attachmentsRoot = filepath.Join(cacheRoot, "attachments")
	historyRoot = filepath.Join(cacheRoot, "history")
	reviewRoot = filepath.Join(cacheRoot, "review")
	exportRoot = filepath.Join(cacheRoot, "export")
	worktreesRoot = filepath.Join(rootDir, "wt")
	for _, d := range []string{cacheRoot, repoCacheRoot, attachmentsRoot, historyRoot, reviewRoot, exportRoot, worktreesRoot} {
		if err := os.MkdirAll(d, 0700); err != nil {
			fmt.Fprintln(os.Stderr, "cannot create cache dir:", err)
			os.Exit(1)
		}
	}
	if isGitRepo(worktreesRoot) {
		fmt.Fprintf(os.Stderr, "%s is a git repo, but webdiff needs it for managed worktrees\n", worktreesRoot)
		os.Exit(1)
	}

	statsManager, err = repostats.New(repostats.Config{
		RootDir: rootDir, WorktreesRoot: worktreesRoot,
	}, indexCache)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repo stats:", err)
		os.Exit(1)
	}
	if err := statsManager.Start(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "initial repo stats:", err)
		os.Exit(1)
	}
	if *pullFlag {
		startRepoPuller(context.Background(), filepath.Join(cacheRoot, "pull.json"))
	}

	// The agent sessions run in Rex. The client connects again until
	// the Rex server is there.
	rexc = newRexClient(*rexSocketFlag)
	go rexc.run(context.Background())
	startSessionWatcher(context.Background())

	errCh := make(chan error, 8)
	agentSocket := *agentSocketFlag
	if agentSocket == "" {
		agentSocket = filepath.Join(cacheRoot, "agent.sock")
	}
	if agentSocket != "off" {
		startAgentSocket(agentSocket, errCh)
	}
	var ts *tailscaleNode
	if *sandboxAPIPortFlag != "" {
		ts, err = newTailscaleNode(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, "tailscale:", err)
			os.Exit(1)
		}
	}
	startSandboxAPI(ts, *sandboxAPIPortFlag, *hubNodesFlag, *sandboxAPIListenFlag, errCh)
	fmt.Fprintln(os.Stderr, "serve:", <-errCh)
	os.Exit(1)
}
