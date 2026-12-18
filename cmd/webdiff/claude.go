package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tomhjp/webdiff/internal/repostats"
)

// Pane is one agent pane (a Rex block) that's a candidate for receiving
// review comments. Label is what the picker shows to the user.
type Pane struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Comment is one review note entered in webdiff. The tuple of
// (file, oldLine, newLine) is rendered into a single-line bullet in
// the prompt; the frontend leaves the unused side empty per the diff
// state of the line that was clicked.
type Comment struct {
	File    string `json:"file"`
	OldLine string `json:"oldLine"`
	NewLine string `json:"newLine"`
	Text    string `json:"text"`
	// Author is the name of the agent that wrote the comment (see
	// review.go), or "" for a comment of the user.
	Author string `json:"author,omitempty"`
}

// wdSessionRepo maps a *-wd session name to the repo it was spawned
// for, populated by ensureAgentSession.
var (
	wdSessionsMu sync.RWMutex
	// wdSessionRepo is consumed by onRexTurnEnd when broadcasting
	// turn-ended events so subscribers
	// know which repo to sync without having to reverse-derive the path
	// from the session name (which can ambiguate when repos in rootDir
	// and worktreesRoot share a basename).
	wdSessionRepo = map[string]repoRef{}
)

// turnEvent fires when a *-wd session transitions from "spinning" to
// "idle" — our proxy for "the agent just finished its turn." The
// payload carries enough for a sync client to act without another
// round-trip to the server.
type turnEvent struct {
	Kind    string `json:"kind"`    // "repos" or "worktrees"
	Name    string `json:"name"`    // repo basename / URL slug
	Session string `json:"session"` // Rex session label
	TS      int64  `json:"ts"`      // unix milliseconds
}

var (
	turnSubsMu sync.Mutex
	turnSubs   = map[chan turnEvent]struct{}{}
)

func subscribeTurnEvents() (<-chan turnEvent, func()) {
	ch := make(chan turnEvent, 32)
	turnSubsMu.Lock()
	turnSubs[ch] = struct{}{}
	turnSubsMu.Unlock()
	return ch, func() {
		turnSubsMu.Lock()
		delete(turnSubs, ch)
		turnSubsMu.Unlock()
		close(ch)
	}
}

// broadcastTurnEvent is non-blocking: slow subscribers drop events
// rather than backing up the Rex client. Subscribers are expected to be
// idempotent (a missed event just means the next agent turn re-fires
// the sync).
func broadcastTurnEvent(ev turnEvent) {
	turnSubsMu.Lock()
	defer turnSubsMu.Unlock()
	for ch := range turnSubs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// recordRepoSession is called by ensureAgentSession on every cache hit
// or miss to keep wdSessionRepo current with the live sessions. The
// caller is the only place a *-wd session is created or observed by
// name+repo together, so this is the right registration point.
func recordRepoSession(sessionName, repoPath string) {
	var kind string
	switch {
	// worktreesRoot is inside rootDir, so it has to be tested first or
	// every worktree would register as the repo "wt".
	case worktreesRoot != "" && strings.HasPrefix(repoPath, worktreesRoot+string(os.PathSeparator)):
		kind = "worktrees"
	case rootDir != "" && strings.HasPrefix(repoPath, rootDir+string(os.PathSeparator)):
		kind = "repos"
	default:
		return // not under either root — nothing to broadcast for
	}
	slug := worktreeSlug(repoPath)
	ref := repoRef{
		abs:  repoPath,
		kind: kind,
		name: slug,
		url:  "/" + kind + "/" + slug + "/",
	}
	wdSessionsMu.Lock()
	wdSessionRepo[sessionName] = ref
	wdSessionsMu.Unlock()
}

// startSessionWatcher watches every *-wd session for the end of an
// agent turn.
//
// Rex reports it: rexClient follows each agent's OSC 7501 status or
// Claude Code's title, and calls onRexTurnEnd. While an agent works, its
// scrollback is archived every rexHistoryInterval.
func startSessionWatcher(ctx context.Context) {
	rexc.onTurnEnd = onRexTurnEnd
	go func() {
		t := time.NewTicker(rexHistoryInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				for _, s := range rexc.snapshot() {
					if s.spinning && isWebdiffSession(s.Label) {
						captureHistory(ctx, s.Label, s.Created, false)
					}
				}
			}
		}
	}()
}

// rexHistoryInterval is how often the scrollback of a working Rex agent
// is archived. A turn end always archives it too.
const rexHistoryInterval = 15 * time.Second

// onRexTurnEnd broadcasts a turn event for a Rex session whose agent
// stopped working, and archives the session's scrollback.
func onRexTurnEnd(s rexSession) {
	if !isWebdiffSession(s.Label) {
		return
	}
	wdSessionsMu.RLock()
	ref, ok := wdSessionRepo[s.Label]
	wdSessionsMu.RUnlock()
	if !ok {
		ref, ok = sessionRepoRef(s.Label)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	captureHistory(ctx, s.Label, s.Created, true)
	if ok {
		broadcastTurnEvent(turnEvent{
			Kind:    ref.kind,
			Name:    ref.name,
			Session: s.Label,
			TS:      time.Now().UnixMilli(),
		})
	}
}

// maxAttachmentBytes is the upper bound on a single attachment after
// base64 decoding. 20 MB comfortably covers logs and small binaries
// without inviting OOM from a runaway upload; the base64'd JSON body
// itself lands ~27 MB which still fits well inside default http body
// limits.
const maxAttachmentBytes = 20 * 1024 * 1024

// attachmentNameRE strips a filename down to characters safe in a
// disk path (and a terminal copy-paste). Anything outside the
// allowed set collapses to a single underscore so two adjacent bad
// runs don't blow the name out.
var attachmentNameRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// sanitizeAttachmentName turns a user-supplied filename into one safe
// to write to disk. Drops directory components, normalises bad chars
// to underscores, caps the length, and substitutes a sensible default
// when the input strips down to nothing.
func sanitizeAttachmentName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == "\\" {
		name = ""
	}
	name = attachmentNameRE.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		name = "attachment.txt"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	return name
}

// defaultRemote returns the name of the remote to fetch from. See
// repostats.DefaultRemote.
func defaultRemote(repo string) (string, bool) {
	return repostats.DefaultRemote(repo)
}

// mainBranch returns the name of the main branch of repo: "main" or
// "master". It uses the name of the first ref from repostats.MainRefs
// that exists.
// It returns "main" when no ref exists.
func mainBranch(repo, remote string) string {
	for _, ref := range repostats.MainRefs(remote) {
		if exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Run() == nil {
			return ref[strings.LastIndex(ref, "/")+1:]
		}
	}
	return "main"
}

// fetchRemoteMain updates the tracking ref without moving the local main
// branch (see mainBranch). Do not force the update: a rewritten remote
// must not replace the diff base without an explicit decision.
func fetchRemoteMain(repo, remote string) error {
	name := mainBranch(repo, remote)
	ref := "refs/heads/" + name + ":refs/remotes/" + remote + "/" + name
	out, err := exec.Command("git", "-C", repo, "fetch", remote, ref).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// fetchPullHead fetches the head of GitHub pull request n from remote
// to refs/webdiff/pull/<n>, and returns that ref. The ref is not under
// refs/remotes/, so "git fetch --prune" does not delete it.
func fetchPullHead(repo, remote string, n int) (string, error) {
	ref := "refs/webdiff/pull/" + strconv.Itoa(n)
	out, err := exec.Command("git", "-C", repo, "fetch", "--no-tags", remote, "+refs/pull/"+strconv.Itoa(n)+"/head:"+ref).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("fetch pull request #%d: %w: %s", n, err, strings.TrimSpace(string(out)))
	}
	return ref, nil
}

// worktreeCreate is a request to create a managed worktree.
type worktreeCreate struct {
	// Repo is the name of the repo or managed worktree to start from,
	// and Kind is "repos" (the default) or "worktrees".
	Repo   string `json:"repo"`
	Kind   string `json:"kind"`
	Branch string `json:"branch"`
	// FromMain starts a new branch from main, not from HEAD of Repo.
	FromMain bool `json:"fromMain"`
	// PR is the number of a GitHub pull request. The new branch
	// starts at the head of the pull request, from
	// refs/pull/<PR>/head of the default remote. This also works
	// for a pull request from a fork. The default branch name is
	// "review/pr-<PR>".
	PR int `json:"pr"`
}

// createWorktree creates a managed worktree at
// `<worktreesRoot>/<repo>/<leaf>` from a repo or managed worktree,
// and returns its flattened `<repo>-<leaf>` slug (see worktreeSlug),
// its path, and whether it is new. If the worktree is there already,
// it returns it. If the branch already exists locally git just checks it
// out into the new worktree; otherwise it's created via `-b` from the
// fetched <remote>/main or <remote>/master (when "from main" is set), the current HEAD, or
// <remote>/<branch> if the branch already exists on the remote. The
// remote is resolved via defaultRemote rather than hardcoding "origin".
// An error is an actionError.
func createWorktree(ctx context.Context, req worktreeCreate) (name, wtPath string, created bool, err error) {
	req.Repo = strings.TrimSpace(req.Repo)
	req.Branch = strings.TrimSpace(req.Branch)
	if req.PR < 0 {
		return "", "", false, actionErrorf(http.StatusBadRequest, "bad pull request number")
	}
	if req.PR > 0 && req.Branch == "" {
		req.Branch = "review/pr-" + strconv.Itoa(req.PR)
	}
	if req.Repo == "" || req.Branch == "" {
		return "", "", false, actionErrorf(http.StatusBadRequest, "repo and branch required")
	}
	if req.Kind == "" {
		req.Kind = "repos"
	}
	ref, ok := resolveRepoRef("/" + req.Kind + "/" + req.Repo + "/")
	if !ok || !isGitRepo(ref.abs) {
		return "", "", false, actionErrorf(http.StatusNotFound, "unknown repo")
	}
	leaf := worktreeLeaf(req.Branch)
	if leaf == "" {
		return "", "", false, actionErrorf(http.StatusBadRequest, "branch name has no usable characters")
	}
	parent := ref.name
	if ref.kind == "worktrees" {
		var found bool
		parent, found = worktreeParentRepo(ref.abs)
		if !found {
			return "", "", false, actionErrorf(http.StatusBadRequest, "worktree has no parent repo")
		}
	}
	name = parent + "-" + leaf
	wtPath = filepath.Join(worktreesRoot, parent, leaf)
	if _, err := os.Stat(wtPath); err == nil {
		return name, wtPath, false, nil
	}
	// Slugs flatten two path segments, so distinct paths can collide.
	// Refuse rather than shadow an existing worktree, which resolveRepoRef
	// would then resolve to whichever sorts first.
	for _, wt := range listManagedWorktrees() {
		if wt.Name == name {
			return "", "", false, actionErrorf(http.StatusConflict, "worktree slug %s is already taken by %s", name, wt.Path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0700); err != nil {
		return "", "", false, actionErrorf(http.StatusInternalServerError, "cannot create worktree parent dir: %v", err)
	}

	remote, hasRemote := defaultRemote(ref.abs)
	if req.PR > 0 && !hasRemote {
		return "", "", false, actionErrorf(http.StatusBadRequest, "the repo has no remote to fetch the pull request from")
	}
	if hasRemote {
		if err := fetchRemoteMain(ref.abs, remote); err != nil {
			return "", "", false, actionErrorf(http.StatusBadGateway, "fetch remote main: %v", err)
		}
		if req.PR == 0 {
			exec.Command("git", "-C", ref.abs, "fetch", remote, req.Branch).Run()
		}
	}

	localExists := exec.Command("git", "-C", ref.abs, "rev-parse", "--verify", "refs/heads/"+req.Branch).Run() == nil
	remoteBranch := "refs/remotes/" + remote + "/" + req.Branch
	remoteExists := hasRemote && req.PR == 0 && exec.Command("git", "-C", ref.abs, "rev-parse", "--verify", remoteBranch).Run() == nil

	var addCmd *exec.Cmd
	if localExists {
		addCmd = exec.Command("git", "-C", ref.abs, "worktree", "add", wtPath, req.Branch)
	} else if req.PR > 0 {
		prRef, err := fetchPullHead(ref.abs, remote, req.PR)
		if err != nil {
			return "", "", false, actionErrorf(http.StatusBadGateway, "%v", err)
		}
		addCmd = exec.Command("git", "-C", ref.abs, "worktree", "add", "-b", req.Branch, wtPath, prRef)
	} else if remoteExists {
		addCmd = exec.Command("git", "-C", ref.abs, "worktree", "add", "-b", req.Branch, wtPath, remoteBranch)
	} else if req.FromMain {
		base := mainBranch(ref.abs, remote)
		if hasRemote {
			if exec.Command("git", "-C", ref.abs, "rev-parse", "--verify", "refs/remotes/"+remote+"/"+base).Run() == nil {
				base = "refs/remotes/" + remote + "/" + base
			}
		}
		addCmd = exec.Command("git", "-C", ref.abs, "worktree", "add", "-b", req.Branch, wtPath, base)
	} else {
		addCmd = exec.Command("git", "-C", ref.abs, "worktree", "add", "-b", req.Branch, wtPath)
	}
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", "", false, actionErrorf(http.StatusBadGateway, "git worktree add failed: %s", strings.TrimSpace(string(out)))
	}
	if statsManager != nil {
		if err := statsManager.RefreshDiscovery(ctx); err != nil {
			return "", "", false, actionErrorf(http.StatusInternalServerError, "refresh worktree stats: %v", err)
		}
	}
	return name, wtPath, true, nil
}

// handleWorktreeCreate is the agent API of createWorktree: a POST of a
// worktreeCreate. The reply has the path and the URL of the diff page.
func handleWorktreeCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req worktreeCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	name, wtPath, _, err := createWorktree(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), httpStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"url":  webURL + "/worktrees/" + name + "/",
		"path": wtPath,
	})
}

// removeWorktree tears down a managed worktree: kills its agent
// sessions (if any), runs `git worktree remove --force` so uncommitted
// throwaway work doesn't block teardown, and wipes the warm diff
// cache for it. Falls back to RemoveAll for the dir if git left
// anything behind (e.g. a manually-corrupted worktree). An error is an
// actionError.
func removeWorktree(ctx context.Context, ref repoRef) error {
	for _, sessName := range checkoutSessionNames(ctx, ref.abs) {
		// Removing the worktree kills the session and the scrollback with
		// it; archive it first so the history survives the teardown.
		snapshotSessionHistory(ctx, sessName)
		if err := killSession(ctx, sessName); err != nil {
			return actionErrorf(http.StatusBadGateway, "kill session: %v", err)
		}
	}
	// Outside the loop above: the usual order is that the session died on
	// its own (leaving its archive flagged live) and only later did the
	// user remove the worktree. Removing the worktree is unambiguously
	// deliberate either way, and once the directory is gone there's nothing
	// left to resume into.
	clearCheckoutSessionsLive(ref.abs)

	// `git worktree remove` needs to run from inside the parent repo, not
	// the worktree itself (the worktree's git common dir tells us where).
	parent, ok := worktreeParentGitDir(ref.abs)
	if ok {
		removeCmd := exec.Command("git", "-C", parent, "worktree", "remove", "--force", ref.abs)
		if out, err := removeCmd.CombinedOutput(); err != nil {
			// Fall through to filesystem removal — the parent repo may
			// already be gone, in which case the orphan worktree dir is
			// all that's left.
			_ = out
		}
	}
	// Belt-and-braces: ensure both the worktree dir and its diff cache
	// are gone regardless of how `git worktree remove` fared.
	_ = os.RemoveAll(ref.abs)
	_ = indexCache.Remove("worktrees-" + ref.name)
	// The agent comments are about this worktree only. A new worktree
	// with the same name must not get them.
	if reviewRoot != "" {
		reviewMu.Lock()
		_ = saveReview(ref, nil)
		reviewMu.Unlock()
	}
	// Don't leave an empty `wt/<repo>` behind. Remove, not RemoveAll, so
	// it no-ops while sibling worktrees are still there.
	if grouping := filepath.Dir(ref.abs); grouping != worktreesRoot {
		_ = os.Remove(grouping)
	}
	// If the worktree was already broken before we touched it, git's
	// remove command was skipped above and any registered worktree
	// metadata in some parent repo's .git/worktrees/ is now stale.
	// Prune every known repo so future `git worktree list` calls stay
	// clean. Cheap — one tiny git call per repo.
	pruneAllRepos()
	if err := statsManager.RefreshDiscovery(ctx); err != nil {
		return actionErrorf(http.StatusInternalServerError, "refresh repo stats: %v", err)
	}
	return nil
}

// handleWorktreeRemove is the agent API of removeWorktree: a POST of
// {"name": "<slug>"}.
func handleWorktreeRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	ref, ok := resolveRepoRef("/worktrees/" + req.Name + "/")
	if !ok || ref.kind != "worktrees" {
		http.Error(w, "unknown worktree", http.StatusNotFound)
		return
	}
	if err := removeWorktree(r.Context(), ref); err != nil {
		http.Error(w, err.Error(), httpStatus(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pruneAllRepos runs `git worktree prune` against every git repo
// directly under rootDir. Called after a worktree removal to clear
// stale `.git/worktrees/<name>` entries that the worktree's parent
// repo may still be holding — typically for broken worktrees where
// our preferred `git -C <parent> worktree remove` path didn't run.
func pruneAllRepos() {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sub := filepath.Join(rootDir, e.Name())
		if !isGitRepo(sub) {
			continue
		}
		_ = exec.Command("git", "-C", sub, "worktree", "prune").Run()
	}
}

// worktreeParentGitDir returns the parent repo's working tree path
// for a managed worktree, derived from `git rev-parse
// --git-common-dir`. The result is what we pass to `git -C` for
// `worktree remove`. ok=false when git can't introspect the dir
// (orphaned worktree) — the caller falls back to plain filesystem
// removal.
func worktreeParentGitDir(wtPath string) (string, bool) {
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
	return filepath.Dir(common), true
}

// worktreeLeaf reduces a branch name to the leaf directory its worktree
// lives in. It removes the configured default branch prefix first. For
// example, with "tomhjp/" configured, "tomhjp/fix-x" becomes "fix-x" and
// "gabriel/queue-metrics" becomes "gabriel-queue-metrics". Any remaining
// path separator folds to a dash
// rather than nesting deeper, since worktreeSlug expects exactly one
// level below the repo. Empty input or input that reduces to nothing
// returns "" — the caller rejects that case so we never create a
// worktree dir with an empty name.
func worktreeLeaf(branch string) string {
	s := strings.ToLower(branch)
	s = strings.TrimPrefix(s, strings.ToLower(defaultBranchPrefix))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		case r == '/':
			b.WriteRune('-')
		}
	}
	// A leading dot would make the dir invisible to managedWorktreePaths.
	return strings.TrimLeft(b.String(), ".")
}

// Limits for ResizePane. Pi needs some columns to draw its UI,
// and a size much larger than any screen is a client bug.
const (
	minPaneColumns = 20
	maxPaneColumns = 500
	minPaneRows    = 5
	maxPaneRows    = 300
	maxCellPx      = 1000
)

// webdiffSessionForPane resolves the session that owns paneID and
// verifies it's webdiff-managed. The `-wd` suffix is webdiff's marker;
// arbitrary user sessions must not be reachable through the sandbox
// service.
// A non-zero status is an HTTP error code with a matching message.
func webdiffSessionForPane(ctx context.Context, paneID string) (name string, status int, msg string) {
	name, _, err := paneSession(ctx, paneID)
	if err != nil {
		return "", http.StatusBadGateway, "look up pane session: " + err.Error()
	}
	if !isWebdiffSession(name) {
		return "", http.StatusForbidden, "session is not webdiff-managed"
	}
	return name, 0, ""
}

// streamDelta finds a drop+keep+append patch that turns the client's
// last-known buffer (`old`) into `new`:
//
//	new = old[drop : drop+keep] + appendLines
//
// Besides ordinary terminal output, this handles full-screen agents such as
// Pi. Pi keeps a live footer at the bottom and inserts completed output just
// above it, so the old buffer is not a prefix of the new one even though most
// of its rows are unchanged. Keeping the longest old suffix that matches the
// new prefix lets wdd and the clients keep those rows and the scroll anchor;
// only the live tail is replaced.
//
// The scan is O(N²) worst case, but normal candidates fail on their first row
// and the winning candidate then consumes almost the entire capture.
func streamDelta(old, new []string) (drop, keep int, appendLines []string) {
	bestDrop, bestKeep := len(old), 0
	for candidate := 0; candidate < len(old); candidate++ {
		n := min(len(old)-candidate, len(new))
		matched := 0
		for matched < n && old[candidate+matched] == new[matched] {
			matched++
		}
		if matched > bestKeep {
			bestDrop, bestKeep = candidate, matched
		}
		// No later suffix can beat this one.
		if bestKeep >= len(old)-candidate-1 {
			break
		}
	}
	// A lone matching row in an otherwise redrawn screen is more likely a
	// coincidental blank/separator than a useful anchor. Preserve the previous
	// all-replace behaviour in that case.
	if bestKeep < 2 && bestKeep < len(old) {
		bestDrop, bestKeep = len(old), 0
	}
	return bestDrop, bestKeep, new[bestKeep:]
}

// ensureAgentSession returns the agent pane in session n of repoPath,
// creating both session and agent process on first call. The session is
// named `<slug>-wd` (or `<slug>-wd<n>` for n > 1, see
// checkoutSessionName) so it's easy to spot in a session list and won't
// collide with the user's own sessions. The sessions are in Rex.
//
// agentID selects which agent to spawn (see resolveAgent); it only
// matters on the creating call, since an existing session is already
// running whatever it was started with.
//
// A new Pi agent gets a session ID that webdiff chooses, and webdiff
// records the ID in the history metadata (see pi_session.go). If
// piSession is set, Pi continues that session, and agentID is ignored.
func ensureAgentSession(ctx context.Context, repoPath string, n int, agentID, piSession string) (Pane, error) {
	name := checkoutSessionName(repoPath, n)
	recordRepoSession(name, repoPath)
	if s, ok := rexc.sessionByLabel(name); ok {
		return Pane{ID: rexPaneID(s.ID, s.Agent), Label: name}, nil
	}
	// A restart recorded the size of the session it killed.
	var size *rexTermSize
	if s, ok := takeRestartSize(name); ok {
		size = &s
	}
	if piSession != "" {
		agentID = piAgentName
	}
	wantName, wantCmd := resolveAgent(agentID)
	if wantName == piAgentName {
		if piSession == "" {
			piSession = newPiSessionID()
		}
		wantCmd = piCommand(wantCmd, piSession)
	} else {
		piSession = ""
	}
	s, err := rexc.createAgentSession(ctx, name, sessionLabel(wantName, repoPath, n), repoPath, wantName, wantName, wantCmd, size)
	if err != nil {
		return Pane{}, err
	}
	pane := Pane{ID: rexPaneID(s.ID, s.Agent), Label: name + " (just spawned)"}
	if piSession != "" {
		recordPiSession(ctx, name, piSession)
	}
	return pane, nil
}

// resumablePiSession returns the Pi session recorded for the history
// instance histID, which must belong to ref, and the number of the
// session that it ran in. A non-zero status is an HTTP error code with
// a matching message.
func resumablePiSession(histID string, ref repoRef) (piSession string, n, status int, msg string) {
	if !historyIDRE.MatchString(histID) {
		return "", 0, http.StatusBadRequest, "bad history id"
	}
	m, ok := readHistoryMeta(histID)
	if !ok {
		return "", 0, http.StatusNotFound, "unknown history entry"
	}
	if !piSessionIDRE.MatchString(m.PiSession) {
		return "", 0, http.StatusConflict, "history entry has no pi session to resume"
	}
	if m.Kind != ref.kind || m.Name != ref.name {
		return "", 0, http.StatusBadRequest, "history entry belongs to another repo"
	}
	return m.PiSession, sessionNumber(m.Session), 0, ""
}

// repoSessionName derives the name of session 1 of a repo path (see
// checkoutSessionName for the other sessions). The
// slug gives something readable in a session list and the `-wd`
// suffix scopes it to this tool without burying the repo name at the
// end of a long prefix. `.`, `:` and spaces are squashed to dashes, so
// that the name is also a valid part of a history id.
func repoSessionName(repoPath string) string {
	base := worktreeSlug(repoPath)
	if base == "" || base == "." || base == "/" {
		base = "default"
	}
	base = strings.NewReplacer(".", "-", ":", "-", " ", "-").Replace(base)
	return base + webdiffSessionSuffix
}

// writeJSONError writes a uniform JSON error body with optional extra
// payload.
func writeJSONError(w http.ResponseWriter, status int, msg string, extra map[string]any) {
	body := map[string]any{"error": msg}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// SessionPane is one Rex terminal block enriched with the session it
// belongs to and the command/title it's currently running. Used by the
// root listing to surface every terminal as a clickable
// jump-into-stream row, independent of the review-comment send flow.
type SessionPane struct {
	Session  string // session label, e.g. "corp-fix-x-wd"
	Index    string // window.block index within the session, e.g. "0.1"
	PaneID   string // a rexPaneID
	Command  string // the foreground process, e.g. "claude" or "vim"
	Title    string // terminal title; only meaningful when distinct from Command
	LastUsed int64  // unix seconds of the last activity; 0 if unknown
}

// listAllPanes returns every Rex terminal block on the host, ordered by
// most recent activity. Used by the root listing's "sessions" section to
// surface every terminal, independent of any webdiff-managed session.
func listAllPanes(ctx context.Context) ([]SessionPane, error) {
	var panes []SessionPane
	for _, b := range rexc.listBlocks(ctx) {
		panes = append(panes, SessionPane{
			Session:  b.Session.Label,
			Index:    b.Index,
			PaneID:   rexPaneID(b.Session.ID, b.BlockID),
			Command:  b.Command,
			Title:    b.Title,
			LastUsed: b.LastUsed,
		})
	}
	sortSessionPanes(panes)
	return panes, nil
}

func sortSessionPanes(panes []SessionPane) {
	sort.Slice(panes, func(i, j int) bool {
		if panes[i].LastUsed != panes[j].LastUsed {
			return panes[i].LastUsed > panes[j].LastUsed
		}
		if panes[i].Session != panes[j].Session {
			return panes[i].Session < panes[j].Session
		}
		return panes[i].Index < panes[j].Index
	})
}
