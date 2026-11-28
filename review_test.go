package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

func listReview(t *testing.T, repo string) []reviewComment {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/review/list?repo="+repo, nil)
	w := httptest.NewRecorder()
	handleReviewList(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d: %s", w.Code, w.Body)
	}
	var res struct {
		Comments []reviewComment `json:"comments"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res.Comments
}

func TestReviewComments(t *testing.T) {
	repoDir, wt := renameTestWorktree(t)
	oldReview := reviewRoot
	reviewRoot = t.TempDir()
	t.Cleanup(func() { reviewRoot = oldReview })

	// main has a.go with 20 lines. The branch changes line 10 and
	// adds sub/b.go.
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, "line")
	}
	selectionWrite(t, repoDir, "a.go", strings.Join(lines, "\n")+"\n")
	selectionGit(t, repoDir, "add", "a.go")
	selectionGit(t, repoDir, "commit", "-qm", "a")
	selectionGit(t, wt, "reset", "-q", "--hard", "main")
	lines[9] = "changed"
	selectionWrite(t, wt, "a.go", strings.Join(lines, "\n")+"\n")
	if err := os.Mkdir(filepath.Join(wt, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	selectionWrite(t, wt, "sub/b.go", "b1\nb2\n")
	selectionGit(t, wt, "add", ".")
	selectionGit(t, wt, "commit", "-qm", "change")
	head := selectionGit(t, wt, "rev-parse", "HEAD")
	const repo = "/worktrees/repo-source/"

	// The diff tells the line numbers that comments use.
	w := httptest.NewRecorder()
	handleReviewDiff(w, httptest.NewRequest(http.MethodGet, "/api/review/diff?repo="+repo, nil))
	wantDiff := "# /worktrees/repo-source/ at " + head + "\n" +
		"# <oldLine> <newLine> <kind> <text>\n" +
		"\n=== a.go\n" +
		"    7     7   line\n" +
		"    8     8   line\n" +
		"    9     9   line\n" +
		"   10     . - line\n" +
		"    .    10 + changed\n" +
		"   11    11   line\n" +
		"   12    12   line\n" +
		"   13    13   line\n" +
		"\n=== sub/b.go\n" +
		"    .     1 + b1\n" +
		"    .     2 + b2\n"
	if w.Code != http.StatusOK || w.Body.String() != wantDiff {
		t.Errorf("diff = %d\n%s\nwant\n%s", w.Code, w.Body, wantDiff)
	}
	w = httptest.NewRecorder()
	handleReviewDiff(w, httptest.NewRequest(http.MethodGet, "/api/review/diff?repo="+repo+"&file=sub/b.go", nil))
	if strings.Contains(w.Body.String(), "a.go") || !strings.Contains(w.Body.String(), "+ b1") {
		t.Errorf("diff of one file = %s", w.Body)
	}

	// Problems: nothing is added.
	code, res := reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"repo": repo,
		"comments": []Comment{
			{File: "a.go", NewLine: "10", Text: "ok"},
			{File: "a.go", NewLine: "1", Text: "not in the diff"},
			{File: "c.go", Text: "not changed"},
			{File: "a.go", NewLine: "10", Text: "  "},
			{NewLine: "3", Text: "overall with a line"},
			{File: "a.go", NewLine: "x", Text: "bad line"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("add with problems: %d %v", code, res)
	}
	problems, _ := res["problems"].([]any)
	if len(problems) != 5 {
		t.Errorf("problems = %v, want 5", problems)
	}
	if got := listReview(t, repo); len(got) != 0 {
		t.Errorf("comments after a failed add: %v", got)
	}

	// HEAD must be the commit that the agent reviewed.
	code, _ = reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"repo": repo,
		"head": "0000",
		"comments": []Comment{
			{Text: "x"},
		},
	})
	if code != http.StatusConflict {
		t.Errorf("add with an old head: %d", code)
	}

	// A path in the checkout finds the checkout.
	code, res = reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"path":   filepath.Join(wt, "sub"),
		"author": "pi",
		"head":   head,
		"comments": []Comment{
			{File: "a.go", NewLine: "8-12", Text: "range"},
			{File: "a.go", OldLine: "10", Text: "removed"},
			{File: "sub/b.go", Text: "file"},
			{Text: " overall "},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("add: %d %v", code, res)
	}
	if res["repo"] != repo {
		t.Errorf("repo = %v", res["repo"])
	}
	got := listReview(t, repo)
	if len(got) != 4 {
		t.Fatalf("list = %+v", got)
	}
	for _, c := range got {
		if c.Author != "pi" || c.Head != head || c.Outdated || c.ID == "" {
			t.Errorf("comment = %+v", c)
		}
	}
	if got[3].Text != "overall" || got[0].NewLine != "8-12" {
		t.Errorf("comments = %+v", got)
	}

	if code, _ := reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"repo":   repo,
		"author": "bad\nname",
		"comments": []Comment{
			{Text: "x"},
		},
	}); code != http.StatusBadRequest {
		t.Errorf("add with a bad author: %d", code)
	}

	// A new commit makes the comments outdated.
	selectionGit(t, wt, "commit", "-q", "--allow-empty", "-m", "more")
	if got := listReview(t, repo); !got[0].Outdated {
		t.Errorf("comment is not outdated after a new commit: %+v", got[0])
	}

	code, res = reviewRequest(t, handleReviewDelete, http.MethodPost, "/api/review/delete", map[string]any{
		"repo": repo,
		"ids":  []string{got[0].ID, got[1].ID},
	})
	if code != http.StatusOK || res["deleted"] != float64(2) {
		t.Errorf("delete: %d %v", code, res)
	}
	if got := listReview(t, repo); len(got) != 2 {
		t.Errorf("list after delete = %+v", got)
	}
	code, _ = reviewRequest(t, handleReviewDelete, http.MethodPost, "/api/review/delete", map[string]any{
		"path": wt,
		"all":  true,
	})
	if code != http.StatusOK {
		t.Errorf("delete all: %d", code)
	}
	if got := listReview(t, repo); len(got) != 0 {
		t.Errorf("list after delete all = %+v", got)
	}
	if _, err := os.Stat(reviewFile(repoRef{kind: "worktrees", name: "repo-source"})); !os.IsNotExist(err) {
		t.Errorf("review file is still there: %v", err)
	}

	if code, _ := reviewRequest(t, handleReviewList, http.MethodGet, "/api/review/list?path="+t.TempDir(), nil); code != http.StatusNotFound {
		t.Errorf("list of a directory that is not a checkout: %d", code)
	}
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

func TestFormatPromptAuthor(t *testing.T) {
	got := formatPrompt("/repos/x", []Comment{
		{File: "a.go", NewLine: "3", Text: "mine"},
		{File: "a.go", NewLine: "4", Text: "theirs", Author: "pi"},
	})
	want := "Review comments from webdiff for /repos/x.\n\n- a.go:3 — mine\n- a.go:4 (from pi) — theirs"
	if got != want {
		t.Errorf("formatPrompt = %q, want %q", got, want)
	}
}

const testPatch = `@@ -1,4 +1,5 @@
 one
-two
+TWO
+2.5
 three
 four
@@ -20,3 +21,3 @@ func f() {
 a
-b
+B
 c
\ No newline at end of file`

func TestWriteNumberedDiff(t *testing.T) {
	lines := parseCanonical([]byte(testPatch))
	var b strings.Builder
	writeNumberedDiff(&b, lines)
	want := "" +
		"    1     1   one\n" +
		"    2     . - two\n" +
		"    .     2 + TWO\n" +
		"    .     3 + 2.5\n" +
		"    3     4   three\n" +
		"    4     5   four\n" +
		"...\n" +
		"   20    21   a\n" +
		"   21     . - b\n" +
		"    .    22 + B\n" +
		"   22    23   c\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

// The diff page keeps the comments of the user on the sandbox, with
// the comments of agents.
func TestReviewSave(t *testing.T) {
	_, wt := renameTestWorktree(t)
	oldReview := reviewRoot
	reviewRoot = t.TempDir()
	t.Cleanup(func() { reviewRoot = oldReview })
	repo := "/worktrees/repo-source"
	head := selectionGit(t, wt, "rev-parse", "HEAD")

	save := func(body map[string]any) (int, reviewComment) {
		t.Helper()
		body["repo"] = repo
		code, res := reviewRequest(t, handleReviewSave, http.MethodPost, "/api/review/save", body)
		var c reviewComment
		if b, err := json.Marshal(res["comment"]); err == nil {
			json.Unmarshal(b, &c)
		}
		return code, c
	}
	code, mine := save(map[string]any{"file": "a.go", "newLine": "3-4", "text": " mine "})
	if code != http.StatusOK || mine.ID == "" || mine.Text != "mine" || mine.Author != "" || mine.Head != head || mine.NewLine != "3-4" {
		t.Fatalf("add: %d %+v", code, mine)
	}
	if code, c := save(map[string]any{"id": mine.ID, "text": "changed", "file": "other.go"}); code != http.StatusOK || c.Text != "changed" || c.File != "a.go" {
		t.Errorf("change: %d %+v", code, c)
	}
	for _, bad := range []map[string]any{
		{"text": "  "},
		{"text": "x", "newLine": "a-b"},
		{"id": "nope", "text": "x"},
	} {
		if code, _ := save(bad); code == http.StatusOK {
			t.Errorf("save %v: no error", bad)
		}
	}

	// An agent adds a comment. A change makes it a comment of the user.
	code, res := reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"repo":     repo,
		"author":   "pi",
		"comments": []map[string]any{{"text": "agent"}},
	})
	if code != http.StatusOK {
		t.Fatalf("add agent comment: %d %v", code, res)
	}
	agentID := res["ids"].([]any)[0].(string)
	if got := listReview(t, repo); len(got) != 2 || got[0].Author != "" || got[1].Author != "pi" {
		t.Errorf("list = %+v", got)
	}

	// Delete all deletes only the comments of agents.
	reviewRequest(t, handleReviewAdd, http.MethodPost, "/api/review/add", map[string]any{
		"repo":     repo,
		"comments": []map[string]any{{"text": "another agent comment"}},
	})
	if code, c := save(map[string]any{"id": agentID, "text": "taken"}); code != http.StatusOK || c.Author != "" {
		t.Errorf("change of an agent comment: %d %+v", code, c)
	}
	if code, _ := reviewRequest(t, handleReviewDelete, http.MethodPost, "/api/review/delete", map[string]any{"repo": repo, "all": true}); code != http.StatusOK {
		t.Errorf("delete all: %d", code)
	}
	got := listReview(t, repo)
	if len(got) != 2 || got[0].ID != mine.ID || got[1].ID != agentID {
		t.Errorf("list after delete all = %+v", got)
	}

	if code, c := save(map[string]any{"text": "again"}); code != http.StatusOK || c.File != "" {
		t.Fatalf("add overall: %d %+v", code, c)
	}
}
