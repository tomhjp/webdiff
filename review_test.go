package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func reviewRequest(t *testing.T, h http.HandlerFunc, method, target string, body any) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = httptest.NewRequest(method, target, strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	w := httptest.NewRecorder()
	h(w, r)
	var res map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("%s %s: bad JSON %q", method, target, w.Body)
	}
	return w.Code, res
}

// TestWorktreeCreateFromPR creates a worktree at the head of a pull
// request, which a fork can own, so it is only at refs/pull/<n>/head.
func TestWorktreeCreateFromPR(t *testing.T) {
	repo, _ := renameTestWorktree(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "clone", "-q", "--bare", repo, remote).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	selectionGit(t, repo, "remote", "add", "origin", remote)
	selectionGit(t, repo, "fetch", "-q", "origin")
	selectionGit(t, repo, "commit", "-q", "--allow-empty", "-m", "pr commit")
	prHead := selectionGit(t, repo, "rev-parse", "HEAD")
	selectionGit(t, repo, "push", "-q", "origin", "HEAD:refs/pull/42/head")
	selectionGit(t, repo, "reset", "-q", "--hard", "HEAD~1")

	code, res := reviewRequest(t, handleWorktreeCreate, http.MethodPost, "/api/worktrees/create", map[string]any{
		"repo": "repo",
		"pr":   42,
	})
	if code != http.StatusOK {
		t.Fatalf("create: %d %v", code, res)
	}
	if res["url"] != "/worktrees/repo-review-pr-42/" {
		t.Errorf("url = %v", res["url"])
	}
	path, _ := res["path"].(string)
	if got := selectionGit(t, path, "rev-parse", "HEAD"); got != prHead {
		t.Errorf("HEAD = %s, want %s", got, prHead)
	}
	if got := selectionGit(t, path, "symbolic-ref", "--short", "HEAD"); got != "review/pr-42" {
		t.Errorf("branch = %s", got)
	}
}
