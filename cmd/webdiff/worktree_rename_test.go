package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func renameTestWorktree(t *testing.T) (string, string) {
	t.Helper()
	oldRoot, oldWT, oldStats, oldPrefix := rootDir, worktreesRoot, statsManager, defaultBranchPrefix
	t.Cleanup(func() {
		rootDir, worktreesRoot, statsManager, defaultBranchPrefix = oldRoot, oldWT, oldStats, oldPrefix
	})
	rootDir = t.TempDir()
	worktreesRoot = filepath.Join(rootDir, "wt")
	statsManager = nil
	defaultBranchPrefix = "tomhjp/"
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	t.Setenv("TMUX", "")
	repo := filepath.Join(rootDir, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	selectionGit(t, repo, "init", "-q", "-b", "main")
	selectionGit(t, repo, "config", "user.name", "Test")
	selectionGit(t, repo, "config", "user.email", "test@example.com")
	selectionGit(t, repo, "commit", "--allow-empty", "-qm", "initial")
	wt := filepath.Join(worktreesRoot, "repo", "source")
	selectionGit(t, repo, "worktree", "add", "-b", "tomhjp/source", wt)
	return repo, wt
}

// requestWorktreeRename renames the worktree name, and returns the new
// path, the HTTP status of the result, and the error.
func requestWorktreeRename(name, branch string) (string, int, error) {
	path, err := renameManagedWorktree(context.Background(), name, branch)
	if err != nil {
		return "", httpStatus(err), err
	}
	return path, http.StatusOK, nil
}

func TestWorktreeRename(t *testing.T) {
	_, wt := renameTestWorktree(t)
	if err := os.WriteFile(filepath.Join(wt, "staged"), []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	selectionGit(t, wt, "add", "staged")
	if err := os.WriteFile(filepath.Join(wt, "untracked"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	status := selectionGit(t, wt, "status", "--porcelain")
	head := selectionGit(t, wt, "rev-parse", "HEAD")
	got, _, err := requestWorktreeRename("repo-source", " tomhjp/new-name ")
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	path := filepath.Join(worktreesRoot, "repo", "new-name")
	if got != path || worktreeSlug(got) != "repo-new-name" {
		t.Fatalf("wrong identity: %s", got)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("old directory still exists: %v", err)
	}
	if got := selectionGit(t, path, "symbolic-ref", "--short", "HEAD"); got != "tomhjp/new-name" {
		t.Fatalf("branch = %s", got)
	}
	if got := selectionGit(t, path, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD changed: %s", got)
	}
	if got := selectionGit(t, path, "status", "--porcelain"); got != status {
		t.Fatalf("changes changed: %s, want %s", got, status)
	}
	if _, ok := resolveRepoRef("/worktrees/repo-source/"); ok {
		t.Fatal("old slug still resolves")
	}
	if ref, ok := resolveRepoRef("/worktrees/repo-new-name/"); !ok || ref.abs != path {
		t.Fatalf("new slug does not resolve: %v", ref)
	}
	if got := selectionGit(t, path, "branch", "--list", "tomhjp/source"); got != "" {
		t.Fatalf("old branch still exists: %s", got)
	}
}

func TestWorktreeRenameRejectsAndRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name   string
		branch string
		status int
		setup  func(*testing.T, string, string)
	}{
		{"empty", "", http.StatusBadRequest, nil},
		{"invalid", "bad name", http.StatusBadRequest, nil},
		{"option", "-oops", http.StatusBadRequest, nil},
		{"traversal", "../escape", http.StatusBadRequest, nil},
		{"empty leaf", "tomhjp/", http.StatusBadRequest, nil},
		{"existing branch", "main", http.StatusConflict, nil},
		{"directory collision", "tomhjp/target", http.StatusConflict, func(t *testing.T, repo, wt string) {
			if err := os.Mkdir(filepath.Join(filepath.Dir(wt), "target"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"slug collision", "tomhjp/tar-get", http.StatusConflict, func(t *testing.T, repo, wt string) {
			// Two different path pairs have the same slug.
			mkWorktree(t, "repo-tar", "get")
		}},
		{"locked move", "tomhjp/target", http.StatusBadGateway, func(t *testing.T, repo, wt string) {
			selectionGit(t, repo, "worktree", "lock", wt)
		}},
		{"detached", "tomhjp/target", http.StatusBadRequest, func(t *testing.T, repo, wt string) {
			selectionGit(t, wt, "checkout", "--detach")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, wt := renameTestWorktree(t)
			if tc.setup != nil {
				tc.setup(t, repo, wt)
			}
			before := currentBranch(wt)
			_, status, err := requestWorktreeRename("repo-source", tc.branch)
			if status != tc.status {
				t.Fatalf("status = %d, want %d: %v", status, tc.status, err)
			}
			if got := currentBranch(wt); got != before {
				t.Fatalf("branch changed after failure: %s, want %s", got, before)
			}
		})
	}
}

func TestWorktreeRenameSameDirectory(t *testing.T) {
	_, wt := renameTestWorktree(t)
	for _, branch := range []string{"tomhjp/source", "TOMHJP/source"} {
		if _, _, err := requestWorktreeRename("repo-source", branch); err != nil || currentBranch(wt) != branch {
			t.Fatalf("same-directory rename: %v", err)
		}
	}
}

func TestWorktreeRenameLiveSession(t *testing.T) {
	c := startTestRex(t)
	for _, branch := range []string{"tomhjp/target", "tomhjp/source.x"} {
		t.Run(branch, func(t *testing.T) {
			_, wt := renameTestWorktree(t)
			if branch == "tomhjp/source.x" {
				if _, _, err := requestWorktreeRename("repo-source", "tomhjp/source-x"); err != nil {
					t.Fatalf("prepare: %v", err)
				}
				wt = filepath.Join(filepath.Dir(wt), "source-x")
			}
			ctx := context.Background()
			oldSession := repoSessionName(wt)
			// A second agent session of the worktree is renamed too.
			oldSecond := checkoutSessionName(wt, 2)
			ids := map[string]string{}
			for _, name := range []string{oldSession, oldSecond} {
				s, err := c.createAgentSession(ctx, name, "sleep · test", wt, "sleep", "sleep", "sleep 300", nil)
				if err != nil {
					t.Fatalf("start a Rex session: %v", err)
				}
				ids[name] = s.ID
				t.Cleanup(func() { c.destroy(context.Background(), s.ID) })
			}
			newPath := filepath.Join(filepath.Dir(wt), worktreeLeaf(branch))
			t.Cleanup(func() {
				wdSessionsMu.Lock()
				for _, session := range []string{oldSession, oldSecond, repoSessionName(newPath), checkoutSessionName(newPath, 2)} {
					delete(wdSessionRepo, session)
				}
				wdSessionsMu.Unlock()
			})
			recordRepoSession(oldSession, wt)
			if _, _, err := requestWorktreeRename(worktreeSlug(wt), branch); err != nil {
				t.Fatalf("rename: %v", err)
			}
			path := filepath.Join(filepath.Dir(wt), worktreeLeaf(branch))
			for old, renamed := range map[string]string{
				oldSession: repoSessionName(path),
				oldSecond:  checkoutSessionName(path, 2),
			} {
				s, ok := c.sessionByLabel(renamed)
				if !ok || s.ID != ids[old] {
					t.Fatalf("session %s: %+v, %v; want the session %s", renamed, s, ok, ids[old])
				}
			}
			wdSessionsMu.RLock()
			ref := wdSessionRepo[repoSessionName(path)]
			wdSessionsMu.RUnlock()
			if ref.abs != path || ref.name != worktreeSlug(path) {
				t.Fatalf("stale session identity: %v", ref)
			}
		})
	}
}

func TestWorktreeRenameUnknown(t *testing.T) {
	renameTestWorktree(t)
	if _, status, err := requestWorktreeRename("missing", "tomhjp/target"); status != http.StatusNotFound {
		t.Fatalf("status = %d, want %d: %v", status, http.StatusNotFound, err)
	}
}
