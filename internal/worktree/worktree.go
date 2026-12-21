// Package worktree makes the managed worktrees of webdiff and wk: the git
// part, and the names. A managed worktree of the repo <root>/<repo> is at
// <root>/wt/<repo>/<leaf> (see Leaf). Its slug is "<repo>-<leaf>", and the
// Rex session of its first agent is SessionName(slug).
package worktree

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tomhjp/webdiff/internal/repostats"
)

// Dir is the name of the directory in the code directory that has the
// managed worktrees.
const Dir = "wt"

// SessionSuffix is the suffix of the name of the Rex session of the first
// agent of a checkout.
const SessionSuffix = "-wd"

// SessionName returns the name of the Rex session of the first agent of
// the checkout with slug. ".", ":" and spaces become dashes, so that the
// name is also a valid part of a history ID.
func SessionName(slug string) string {
	return strings.NewReplacer(".", "-", ":", "-", " ", "-").Replace(slug) + SessionSuffix
}

// MaxSessions is the largest number of agent sessions of one checkout.
const MaxSessions = 20

// NumberedSessionName returns the name of agent session n of the checkout
// with slug: SessionName(slug) for n < 2, else the number after it, such
// as "corp-wd2".
func NumberedSessionName(slug string, n int) string {
	if n < 2 {
		return SessionName(slug)
	}
	return SessionName(slug) + strconv.Itoa(n)
}

// Leaf returns the name of the directory of the worktree of branch. It
// removes prefix (for example "tomhjp/") first. For example, with the
// prefix "tomhjp/", "tomhjp/fix-x" becomes "fix-x" and
// "gabriel/queue-metrics" becomes "gabriel-queue-metrics". A remaining
// slash becomes a dash, so that the worktree is one level below the repo.
// Leaf returns "" if no usable characters remain. The caller must refuse
// that, so that no worktree directory has an empty name.
func Leaf(branch, prefix string) string {
	s := strings.ToLower(branch)
	s = strings.TrimPrefix(s, strings.ToLower(prefix))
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
	// A leading dot would hide the directory from the scans of the
	// managed worktrees.
	return strings.TrimLeft(b.String(), ".")
}

// MainRepo returns the top directory of the main repo of the checkout
// that has dir: the repo itself, or the parent repo of a worktree.
func MainRepo(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", fmt.Errorf("%s is not in a git checkout", dir)
	}
	common := strings.TrimSpace(string(out))
	if filepath.Base(common) != ".git" {
		return "", fmt.Errorf("%s is not a repo with a .git directory", common)
	}
	return filepath.Dir(common), nil
}

// MainBranch returns the name of the main branch of repo: "main" or
// "master". It uses the name of the first ref from repostats.MainRefs
// that exists. It returns "main" when no ref exists.
func MainBranch(repo, remote string) string {
	for _, ref := range repostats.MainRefs(remote) {
		if exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", ref).Run() == nil {
			return ref[strings.LastIndex(ref, "/")+1:]
		}
	}
	return "main"
}

// FetchRemoteMain updates the tracking ref of the main branch without a
// change to the local main branch (see MainBranch). It does not force
// the update: a rewritten remote must not replace the diff base without
// an explicit decision.
func FetchRemoteMain(repo, remote string) error {
	name := MainBranch(repo, remote)
	ref := "refs/heads/" + name + ":refs/remotes/" + remote + "/" + name
	out, err := exec.Command("git", "-C", repo, "fetch", remote, ref).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// PullRef returns the ref that Fetch fetches the head of GitHub pull
// request n to. It is not under refs/remotes/, so "git fetch --prune" does
// not delete it.
func PullRef(n int) string {
	return "refs/webdiff/pull/" + strconv.Itoa(n)
}

// FetchOptions are the options of Fetch.
type FetchOptions struct {
	// Branch is a branch to fetch to <remote>/<Branch>, if the remote
	// has it.
	Branch string
	// PR is the number of a GitHub pull request to fetch to PullRef(PR),
	// or 0.
	PR int
}

// Fetch fetches from the default remote of repo (see
// repostats.DefaultRemote) with one git fetch, to save round trips: the
// main branch (as FetchRemoteMain does), the branch if the remote has
// it, and the head of the pull request. It returns the remote, or "" if
// repo has no remote.
func Fetch(repo string, opts FetchOptions) (string, error) {
	remote, ok := repostats.DefaultRemote(repo)
	if !ok {
		if opts.PR > 0 {
			return "", ErrNoRemote
		}
		return "", nil
	}
	name := MainBranch(repo, remote)
	// The main branch is not forced, as in FetchRemoteMain.
	args := []string{"-C", repo, "fetch", remote, "refs/heads/" + name + ":refs/remotes/" + remote + "/" + name}
	if opts.Branch != "" {
		// A pattern does not fail when the remote does not have the
		// branch. A branch name cannot have "*", so the pattern
		// matches the branch, and only branches whose names start
		// with its name.
		args = append(args, "+refs/heads/"+opts.Branch+"*:refs/remotes/"+remote+"/"+opts.Branch+"*")
	}
	if opts.PR > 0 {
		args = append(args, "+refs/pull/"+strconv.Itoa(opts.PR)+"/head:"+PullRef(opts.PR))
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		return remote, fmt.Errorf("git fetch %s: %w: %s", remote, err, strings.TrimSpace(string(out)))
	}
	return remote, nil
}

// ErrNoRemote is the error of Add for a pull request in a repo with no
// remote.
var ErrNoRemote = errors.New("the repo has no remote to fetch the pull request from")

// AddOptions are the options of Add.
type AddOptions struct {
	// Src is the repo or worktree to start from.
	Src string
	// Path is the directory of the new worktree.
	Path string
	// Branch is the branch of the new worktree.
	Branch string
	// FromMain starts a new branch from main, not from HEAD of Src.
	FromMain bool
	// PR is the number of a GitHub pull request. If it is not 0, the new
	// branch starts at the head of the pull request, from
	// refs/pull/<PR>/head of the default remote. This also works for a
	// pull request from a fork.
	PR int
	// Fetched tells Add that the caller did the Fetch for these options
	// already.
	Fetched bool
}

// Add makes a worktree. It first fetches (see Fetch) main, and the
// branch or the head of the pull request, unless opts.Fetched. If the
// branch exists locally, the worktree checks it out. Else Add makes the
// branch from the head of the pull request, from <remote>/<branch> if the
// remote has the branch, from <remote>/main (or the local main) with
// FromMain, or else from HEAD of Src. An error from git is about the
// remote or the repo.
func Add(opts AddOptions) error {
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o700); err != nil {
		return fmt.Errorf("cannot create the parent directory of the worktree: %w", err)
	}
	git := func(args ...string) *exec.Cmd {
		return exec.Command("git", append([]string{"-C", opts.Src}, args...)...)
	}
	remote, hasRemote := repostats.DefaultRemote(opts.Src)
	if opts.PR > 0 && !hasRemote {
		return ErrNoRemote
	}
	if hasRemote && !opts.Fetched {
		fo := FetchOptions{
			PR: opts.PR,
		}
		if opts.PR == 0 {
			fo.Branch = opts.Branch
		}
		if _, err := Fetch(opts.Src, fo); err != nil {
			return err
		}
	}

	localExists := git("rev-parse", "--verify", "refs/heads/"+opts.Branch).Run() == nil
	remoteBranch := "refs/remotes/" + remote + "/" + opts.Branch
	remoteExists := hasRemote && opts.PR == 0 && git("rev-parse", "--verify", remoteBranch).Run() == nil

	var add *exec.Cmd
	switch {
	case localExists:
		add = git("worktree", "add", opts.Path, opts.Branch)
	case opts.PR > 0:
		add = git("worktree", "add", "-b", opts.Branch, opts.Path, PullRef(opts.PR))
	case remoteExists:
		add = git("worktree", "add", "-b", opts.Branch, opts.Path, remoteBranch)
	case opts.FromMain:
		base := MainBranch(opts.Src, remote)
		if hasRemote && git("rev-parse", "--verify", "refs/remotes/"+remote+"/"+base).Run() == nil {
			base = "refs/remotes/" + remote + "/" + base
		}
		add = git("worktree", "add", "-b", opts.Branch, opts.Path, base)
	default:
		add = git("worktree", "add", "-b", opts.Branch, opts.Path)
	}
	if out, err := add.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
