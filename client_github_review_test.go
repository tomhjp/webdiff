package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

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

func TestParsePatch(t *testing.T) {
	f := parsePatch(testPatch)
	wantLeft := map[int]int{1: 0, 2: 0, 3: 0, 4: 0, 20: 1, 21: 1, 22: 1}
	wantRight := map[int]int{1: 0, 2: 0, 3: 0, 4: 0, 5: 0, 21: 1, 22: 1, 23: 1}
	if !reflect.DeepEqual(f.left, wantLeft) {
		t.Errorf("left = %v, want %v", f.left, wantLeft)
	}
	if !reflect.DeepEqual(f.right, wantRight) {
		t.Errorf("right = %v, want %v", f.right, wantRight)
	}
	if f := parsePatch(""); len(f.left) != 0 || len(f.right) != 0 {
		t.Errorf("empty patch = %+v", f)
	}
}

func TestBuildReview(t *testing.T) {
	files := map[string]pullFile{
		"a.go": parsePatch(testPatch),
		"bin":  parsePatch(""),
	}
	comments := []Comment{
		{File: "a.go", NewLine: "2", Text: "one line"},
		{File: "a.go", NewLine: "2-3", Text: "range"},
		{File: "a.go", OldLine: "2", Text: "removed"},
		{File: "a.go", NewLine: "4-22", Text: "two hunks"},
		{File: "a.go", NewLine: "10", Text: "outside"},
		{File: "a.go", Text: "whole file"},
		{Text: "overall"},
		{File: "bin", NewLine: "1", Text: "binary"},
		{File: "gone.go", OldLine: "3-4", Text: "not in PR"},
	}
	got := buildReview(comments, files)
	want := []gitHubReviewComment{
		{Path: "a.go", Body: "one line", Line: 2, Side: "RIGHT"},
		{Path: "a.go", Body: "range", Line: 3, Side: "RIGHT", StartLine: 2, StartSide: "RIGHT"},
		{Path: "a.go", Body: "removed", Line: 2, Side: "LEFT"},
		{Path: "a.go", Body: "Lines 4-22:\n\ntwo hunks", Line: 22, Side: "RIGHT"},
	}
	if !reflect.DeepEqual(got.Comments, want) {
		t.Errorf("comments = %+v, want %+v", got.Comments, want)
	}
	wantBody := "overall\n\n" +
		"**`a.go:10`**\n\noutside\n\n" +
		"**`a.go`**\n\nwhole file\n\n" +
		"**`bin:1`**\n\nbinary\n\n" +
		"**`gone.go (removed lines 3-4)`**\n\nnot in PR"
	if got.Body != wantBody {
		t.Errorf("body = %q, want %q", got.Body, wantBody)
	}
}

func TestParseLineRange(t *testing.T) {
	tests := []struct {
		in         string
		start, end int
		ok         bool
	}{
		{"3", 3, 3, true},
		{"3-7", 3, 7, true},
		{"", 0, 0, false},
		{"0", 0, 0, false},
		{"7-3", 0, 0, false},
		{"x", 0, 0, false},
	}
	for _, tt := range tests {
		start, end, ok := parseLineRange(tt.in)
		if start != tt.start || end != tt.end || ok != tt.ok {
			t.Errorf("parseLineRange(%q) = %d, %d, %v, want %d, %d, %v", tt.in, start, end, ok, tt.start, tt.end, tt.ok)
		}
	}
}

// fakeGitHub is a gitHubAPI that returns canned responses and records
// the requests.
type fakeGitHub struct {
	responses map[string]string
	calls     []string
	posted    any
}

func (f *fakeGitHub) call(ctx context.Context, method, path string, body any, paginate bool) ([]byte, error) {
	key := method + " " + path
	f.calls = append(f.calls, key)
	if body != nil {
		f.posted = body
	}
	resp, ok := f.responses[key]
	if !ok {
		return nil, fmt.Errorf("no response for %s", key)
	}
	return []byte(resp), nil
}

type fakeCheckout struct {
	gitHubInfo
}

func (c fakeCheckout) info(ctx context.Context) (gitHubInfo, error) { return c.gitHubInfo, nil }
func (c fakeCheckout) fetchURL() string                             { return "" }
func (c fakeCheckout) protocol() string                             { return "http" }

func TestPostReview(t *testing.T) {
	src := fakeCheckout{
		gitHubInfo{
			Head:   "aaaa",
			Remote: "git@github.com:owner/proj.git",
		},
	}
	files := `[{"filename":"a.go","patch":` + jsonString(testPatch) + `}][{"filename":"b.go","patch":"@@ -1 +1 @@\n-x\n+y"}]`
	newFake := func() *fakeGitHub {
		return &fakeGitHub{
			responses: map[string]string{
				"GET repos/owner/proj/commits/aaaa/pulls": `[
					{"number": 3, "state": "closed", "html_url": "https://github.com/owner/proj/pull/3", "head": {"sha": "aaaa"}},
					{"number": 7, "state": "open", "html_url": "https://github.com/owner/proj/pull/7", "head": {"sha": "aaaa"}}
				]`,
				"GET repos/owner/proj/pulls/9":                    `{"number": 9, "state": "open", "html_url": "https://github.com/owner/proj/pull/9", "head": {"sha": "bbbb"}}`,
				"GET repos/owner/proj/pulls/7/files?per_page=100": files,
				"POST repos/owner/proj/pulls/7/reviews":           `{"id": 1, "html_url": "https://github.com/owner/proj/pull/7#pullrequestreview-1"}`,
				"GET repos/owner/proj/commits/cccc/pulls":         `[]`,
				"GET repos/owner/proj/pulls/9/files?per_page=100": files,
				"POST repos/owner/proj/pulls/9/reviews":           `{"id": 2}`,
			},
		}
	}
	s := &githubSender{
		repos: repoAllowlist{"owner/proj"},
	}
	req := gitHubCommentsRequest{
		Kind: "repos",
		Name: "proj",
		Head: "aaaa",
		Comments: []Comment{
			{File: "a.go", NewLine: "2", Text: "inline"},
			{File: "b.go", NewLine: "1", Text: " second file "},
			{Text: "overall"},
			{File: "a.go", NewLine: "3", Text: "  "},
		},
	}
	gh := newFake()
	res, err := s.postReview(context.Background(), gh, src, req)
	if err != nil {
		t.Fatal(err)
	}
	want := gitHubCommentsResponse{
		Repo:   "owner/proj",
		PR:     7,
		URL:    "https://github.com/owner/proj/pull/7#pullrequestreview-1",
		Inline: 2,
		InBody: 1,
	}
	if res != want {
		t.Errorf("response = %+v, want %+v", res, want)
	}
	review := gh.posted.(gitHubReview)
	if review.CommitID != "aaaa" || review.Event != "COMMENT" || review.Body != "overall" || len(review.Comments) != 2 || review.Comments[1].Body != "second file" {
		t.Errorf("review = %+v", review)
	}

	// A pending review has no event, and links to the files page.
	gh = newFake()
	req.Pending = true
	res, err = s.postReview(context.Background(), gh, src, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.URL != "https://github.com/owner/proj/pull/7/files" {
		t.Errorf("pending URL = %q", res.URL)
	}
	if review := gh.posted.(gitHubReview); review.Event != "" {
		t.Errorf("pending event = %q", review.Event)
	}
	req.Pending = false

	// The head of the pull request must be the head of the page.
	req.PR = 9
	if _, err := s.postReview(context.Background(), newFake(), src, req); err == nil || !strings.Contains(err.Error(), "send the branch to GitHub") {
		t.Errorf("PR with another head: err = %v", err)
	}
	req.PR = 0

	// No open pull request has the head.
	req.Head = "cccc"
	if _, err := s.postReview(context.Background(), newFake(), src, req); err == nil || !strings.Contains(err.Error(), "no open pull request") {
		t.Errorf("no PR: err = %v", err)
	}
	req.Head = "aaaa"

	req.Comments = []Comment{
		{Text: " "},
	}
	if _, err := s.postReview(context.Background(), newFake(), src, req); err == nil {
		t.Errorf("no comments: no error")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestGHCLI runs ghCLI with a fake gh that records its arguments and
// its input.
func TestGHCLI(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "gh")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$(dirname "$0")/args"
cat > "$(dirname "$0")/stdin"
case "$*" in
*fail*) echo '{"message":"Unprocessable Entity","errors":["Line could not be resolved"]}'; echo 'gh: Unprocessable Entity (HTTP 422)' >&2; exit 1 ;;
esac
echo '{"ok":true}'
`
	if err := os.WriteFile(prog, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	old := ghProgram
	ghProgram = prog
	t.Cleanup(func() { ghProgram = old })

	out, err := ghCLI{}.call(context.Background(), "POST", "repos/o/r/pulls/1/reviews", map[string]string{"body": "hi"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != `{"ok":true}` {
		t.Errorf("output = %q", out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	wantArgs := "api\n--method\nPOST\n-H\nAccept: application/vnd.github+json\n--input\n-\nrepos/o/r/pulls/1/reviews\n"
	if string(args) != wantArgs {
		t.Errorf("args = %q, want %q", args, wantArgs)
	}
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	if string(stdin) != `{"body":"hi"}` {
		t.Errorf("stdin = %q", stdin)
	}

	if _, err := (ghCLI{}).call(context.Background(), "GET", "repos/o/r/pulls/1/files", nil, true); err != nil {
		t.Fatal(err)
	}
	args, _ = os.ReadFile(filepath.Join(dir, "args"))
	if !strings.Contains(string(args), "--paginate\n") || strings.Contains(string(args), "--input") {
		t.Errorf("paginated args = %q", args)
	}

	_, err = ghCLI{}.call(context.Background(), "POST", "fail", map[string]string{}, false)
	if err == nil || !strings.Contains(err.Error(), "HTTP 422") || !strings.Contains(err.Error(), "Line could not be resolved") {
		t.Errorf("error = %v", err)
	}
}

func TestFullBranchView(t *testing.T) {
	commits := []branchCommit{
		{SHA: "a"},
		{SHA: "b"},
	}
	clean := workingTree{}
	dirty := workingTree{
		Changed: true,
	}
	tests := []struct {
		name     string
		selected map[string]bool
		working  workingTree
		commit   string
		want     bool
	}{
		{"all, clean", map[string]bool{"a": true, "b": true, "working": true}, clean, "", true},
		{"all, dirty", map[string]bool{"a": true, "b": true, "working": true}, dirty, "", false},
		{"commits only, dirty", map[string]bool{"a": true, "b": true}, dirty, "", true},
		{"some", map[string]bool{"b": true}, clean, "", false},
		{"commit view", map[string]bool{"b": true}, clean, "b", false},
	}
	for _, tt := range tests {
		if got := fullBranchView(commits, tt.selected, tt.working, tt.commit, nil); got != tt.want {
			t.Errorf("%s: fullBranchView = %v, want %v", tt.name, got, tt.want)
		}
	}
	if fullBranchView(nil, map[string]bool{"working": true}, clean, "", nil) {
		t.Errorf("no commits: fullBranchView = true")
	}
}

// TestPostReviewNeedsAllowedRepo makes sure that the sandbox cannot
// select the repo of the review.
func TestPostReviewNeedsAllowedRepo(t *testing.T) {
	src := fakeCheckout{
		gitHubInfo{
			Head:   "aaaa",
			Remote: "git@github.com:other/repo.git",
		},
	}
	gh := &fakeGitHub{
		responses: map[string]string{},
	}
	s := &githubSender{
		repos: repoAllowlist{"owner/*"},
	}
	req := gitHubCommentsRequest{
		Head: "aaaa",
		Comments: []Comment{
			{Text: "x"},
		},
	}
	if _, err := s.postReview(context.Background(), gh, src, req); err == nil || !strings.Contains(err.Error(), "-github-repos") {
		t.Errorf("err = %v", err)
	}
	if len(gh.calls) != 0 {
		t.Errorf("GitHub calls: %v", gh.calls)
	}
}
