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

// FetchPullHead fetches the head of GitHub pull request n from remote
// to refs/webdiff/pull/<n>, and returns that ref. The ref is not under
// refs/remotes/, so "git fetch --prune" does not delete it.
func FetchPullHead(repo, remote string, n int) (string, error) {
	ref := "refs/webdiff/pull/" + strconv.Itoa(n)
	out, err := exec.Command("git", "-C", repo, "fetch", "--no-tags", remote, "+refs/pull/"+strconv.Itoa(n)+"/head:"+ref).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("fetch pull request #%d: %w: %s", n, err, strings.TrimSpace(string(out)))
	}
	return ref, nil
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
}

// Add makes a worktree. It first fetches main from the default remote
// (see repostats.DefaultRemote), and the branch. If the branch exists
// locally, the worktree checks it out. Else Add makes the branch from the
// head of the pull request, from <remote>/<branch> if the remote has the
// branch, from <remote>/main (or the local main) with FromMain, or else
// from HEAD of Src. An error from git is about the remote or the repo.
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
	if hasRemote {
		if err := FetchRemoteMain(opts.Src, remote); err != nil {
			return fmt.Errorf("fetch remote main: %w", err)
		}
		if opts.PR == 0 {
			git("fetch", remote, opts.Branch).Run()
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
		prRef, err := FetchPullHead(opts.Src, remote, opts.PR)
		if err != nil {
			return err
		}
		add = git("worktree", "add", "-b", opts.Branch, opts.Path, prRef)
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
