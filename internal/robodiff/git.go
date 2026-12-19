package robodiff

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tomhjp/webdiff/internal/gitindex"
)

// emptyTree is the SHA of the empty tree.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Scope is the set of changes that the viewer shows.
type Scope string

const (
	// ScopeUncommitted is HEAD to the working tree, with untracked
	// files that are not ignored.
	ScopeUncommitted Scope = "uncommitted"
	// ScopeBranch is the merge base with the default branch to the
	// working tree.
	ScopeBranch Scope = "branch"
	// ScopeCommit is the last commit.
	ScopeCommit Scope = "commit"
)

// ParseScope returns the scope for a name or its first letter.
func ParseScope(s string) (Scope, error) {
	for _, sc := range []Scope{ScopeUncommitted, ScopeBranch, ScopeCommit} {
		if s == string(sc) || s == string(sc)[:1] {
			return sc, nil
		}
	}
	return "", fmt.Errorf("unknown scope %q; use uncommitted, branch, or commit", s)
}

// gitSafety are -c flags for each git command. The viewer can run on
// objects from the sandbox (docs/robo/README.md, S2), so it uses no
// external diff, textconv, or fsmonitor, and fixed prefixes.
var gitSafety = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.quotePath=false",
	"-c", "diff.external=",
	"-c", "diff.noprefix=false",
	"-c", "diff.mnemonicPrefix=false",
	"-c", "diff.relative=false",
}

// Repo is a git checkout.
type Repo struct {
	Top   string // the top of the working tree
	Name  string // the base name of Top
	cache *gitindex.Cache
	key   string
}

// OpenRepo opens the checkout that holds dir.
func OpenRepo(ctx context.Context, dir string) (*Repo, error) {
	out, err := runGit(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	top := strings.TrimSpace(string(out))
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	sum := sha256.Sum256([]byte(top))
	return &Repo{
		Top:   top,
		Name:  filepath.Base(top),
		cache: gitindex.New(filepath.Join(cacheDir, "robo", "index")),
		key:   hex.EncodeToString(sum[:8]),
	}, nil
}

func runGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, gitSafety...), args...)...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (r *Repo) git(ctx context.Context, env []string, args ...string) (string, error) {
	out, err := runGit(ctx, r.Top, env, args...)
	return strings.TrimSpace(string(out)), err
}

// Range is a base and a target to diff, with the environment that can
// read their objects.
type Range struct {
	Scope  Scope
	Base   string
	Target string
	// Label describes the range, for example "main…working tree".
	Label string
	Env   []string
	// release unlocks the private index. Call Close.
	release func()
}

// Close releases the private index.
func (rg *Range) Close() {
	if rg.release != nil {
		rg.release()
		rg.release = nil
	}
}

// Resolve returns the range of scope. arg, if not "", is the base of the
// branch scope, or the commit of the commit scope (default HEAD).
func (r *Repo) Resolve(ctx context.Context, scope Scope, arg string) (*Range, error) {
	switch scope {
	case ScopeCommit:
		commit := "HEAD"
		if arg != "" {
			commit = arg
		}
		head, err := r.git(ctx, nil, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
		if err != nil {
			return nil, err
		}
		parent, err := r.git(ctx, nil, "rev-parse", "--verify", "-q", head+"~1")
		if err != nil || parent == "" {
			parent = emptyTree
		}
		subject, _ := r.git(ctx, nil, "log", "-1", "--format=%h %s", head)
		return &Range{
			Scope:  scope,
			Base:   parent,
			Target: head,
			Label:  subject,
		}, nil
	case ScopeUncommitted, ScopeBranch:
	default:
		return nil, fmt.Errorf("unknown scope %q", scope)
	}

	env, release, err := r.cache.Acquire(ctx, r.Top, r.key)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	tree, err := r.git(ctx, env, "write-tree")
	if err != nil {
		release()
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	rg := &Range{
		Scope:   scope,
		Target:  tree,
		Env:     env,
		release: release,
	}
	if scope == ScopeUncommitted {
		rg.Base, err = r.git(ctx, env, "rev-parse", "--verify", "HEAD")
		rg.Label = "HEAD…working tree"
	} else {
		var name string
		name, rg.Base, err = r.branchBase(ctx, env, arg)
		rg.Label = name + "…working tree"
	}
	if err != nil {
		rg.Close()
		return nil, err
	}
	return rg, nil
}

// branchBase returns the name of the default branch (or base) and the
// merge base of HEAD with it.
func (r *Repo) branchBase(ctx context.Context, env []string, base string) (name, sha string, err error) {
	candidates := []string{base}
	if base == "" {
		candidates = nil
		if ref, err := r.git(ctx, env, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
			candidates = append(candidates, ref)
		}
		candidates = append(candidates, "origin/main", "main", "origin/master", "master")
	}
	for _, c := range candidates {
		if _, err := r.git(ctx, env, "rev-parse", "--verify", "-q", c+"^{commit}"); err != nil {
			continue
		}
		mb, err := r.git(ctx, env, "merge-base", "HEAD", c)
		if err != nil {
			continue
		}
		return c, mb, nil
	}
	return "", "", errors.New("no default branch found for the branch scope; use -base")
}

// Fingerprint returns a short string that changes when the diff of the
// scope can change. It is cheap enough to call every few seconds.
func (r *Repo) Fingerprint(ctx context.Context, scope Scope, arg string) (string, error) {
	if scope == ScopeCommit {
		if arg != "" {
			return arg, nil // a commit does not change
		}
		return r.git(ctx, nil, "rev-parse", "HEAD")
	}
	rg, err := r.Resolve(ctx, scope, arg)
	if err != nil {
		return "", err
	}
	defer rg.Close()
	return rg.Base + " " + rg.Target, nil
}

// Stat is the size of a change.
type Stat struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

// parseShortstat reads " 3 files changed, 10 insertions(+), 2 deletions(-)".
func parseShortstat(s string) Stat {
	var st Stat
	for _, part := range strings.Split(s, ",") {
		var n int
		var word string
		if _, err := fmt.Sscan(strings.TrimSpace(part), &n, &word); err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(word, "file"):
			st.Files = n
		case strings.HasPrefix(word, "insertion"):
			st.Added = n
		case strings.HasPrefix(word, "deletion"):
			st.Removed = n
		}
	}
	return st
}

// DiffStat returns the size of the diff of rg.
func (r *Repo) DiffStat(ctx context.Context, rg *Range) (Stat, error) {
	out, err := r.git(ctx, rg.Env, "diff", "--shortstat", "--no-ext-diff", "--no-textconv", "-M", rg.Base, rg.Target, "--")
	return parseShortstat(out), err
}

// Commit is a commit of the branch.
type Commit struct {
	SHA     string
	Short   string
	Subject string
	When    string // for example "3 hours ago"
	Stat    Stat
}

// maxCommits is the most commits that Commits returns.
const maxCommits = 200

// Commits returns the commits from base to HEAD, newest first.
func (r *Repo) Commits(ctx context.Context, base string) ([]Commit, error) {
	out, err := r.git(ctx, nil, "log", fmt.Sprintf("-%d", maxCommits), "--no-merges", "-M",
		"--format=%x00%H%x1f%h%x1f%cr%x1f%s", "--shortstat", base+"..HEAD", "--")
	if err != nil {
		return nil, err
	}
	var cs []Commit
	for _, rec := range strings.Split(out, "\x00") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		head, stat, _ := strings.Cut(rec, "\n")
		f := strings.SplitN(head, "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		cs = append(cs, Commit{
			SHA:     f[0],
			Short:   f[1],
			When:    f[2],
			Subject: f[3],
			Stat:    parseShortstat(strings.TrimSpace(stat)),
		})
	}
	return cs, nil
}
