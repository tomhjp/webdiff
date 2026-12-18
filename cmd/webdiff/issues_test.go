package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tomhjp/webdiff/internal/prs"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// The tests of the issue parser are in package prs.

// The issues of a target come from the issue lines of its commits, the
// oldest first, with no repeats.
func TestTargetCommitIssues(t *testing.T) {
	target := repostats.Target{
		CommitList: []repostats.Commit{
			{IssueLines: []string{"Updates #1", "Updates tailscale/corp#2"}},
			{IssueLines: []string{"Fixes #3", "Updates #1"}},
		},
	}
	want := []prs.Issue{
		{Repo: "", Number: 1},
		{Repo: "tailscale/corp", Number: 2},
		{Repo: "", Number: 3},
	}
	if got := targetCommitIssues(target); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestWriteGroupIssues(t *testing.T) {
	write := func(gi groupIssues) string {
		var b strings.Builder
		writeGroupIssues(&b, gi)
		return b.String()
	}

	// No issues: a button to add them.
	got := write(groupIssues{
		Branch: "tomhjp/foo",
		Base:   "tailscale/corp",
	})
	for _, want := range []string{
		`data-branch="tomhjp/foo"`,
		`data-repo="tailscale/corp"`,
		`class="issue-edit issue-add"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no issues: %s does not contain %s", got, want)
		}
	}

	// Issues from commits only: no edit button.
	got = write(groupIssues{
		Branch: "tomhjp/foo",
		Base:   "tailscale/corp",
		Issues: []prs.Issue{{Repo: "tailscale/corp", Number: 1}, {Repo: "tailscale/tailscale", Number: 2}},
	})
	for _, want := range []string{
		`<a class="issue-link" href="https://github.com/tailscale/corp/issues/1" target="_blank" rel="noopener" title="tailscale/corp#1">#1</a>`,
		`>oss#2</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("commit issues: %s does not contain %s", got, want)
		}
	}
	if strings.Contains(got, "issue-edit") {
		t.Errorf("commit issues: %s has an edit button", got)
	}

	// Issues that the user wrote: an edit button, with the labels to
	// edit.
	manual := []prs.Issue{{Repo: "tailscale/corp", Number: 1}, {Repo: "o/r", Number: 5}}
	got = write(groupIssues{
		Branch: "tomhjp/foo",
		Base:   "tailscale/corp",
		Issues: manual,
		Manual: manual,
	})
	for _, want := range []string{`data-manual="#1 o/r#5"`, `class="issue-edit"`} {
		if !strings.Contains(got, want) {
			t.Errorf("manual issues: %s does not contain %s", got, want)
		}
	}

	// A group with no branch and no issues shows nothing.
	if got := write(groupIssues{}); got != "" {
		t.Errorf("no branch: got %q", got)
	}
}

func TestBranchIssuesAPI(t *testing.T) {
	old := branchIssues
	t.Cleanup(func() { branchIssues = old })
	path := filepath.Join(t.TempDir(), "sub", "branch-issues.json")
	branchIssues = prs.LoadStore(path)

	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleBranchIssues(w, httptest.NewRequest(http.MethodPost, "/api/branch-issues", strings.NewReader(body)))
		return w
	}
	if w := post(`{"branch":"tomhjp/foo","repo":"tailscale/gotst","issues":"#1, corp#2"}`); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	want := []prs.Issue{{Repo: "tailscale/gotst", Number: 1}, {Repo: "tailscale/corp", Number: 2}}
	if got := branchIssues.Get("tomhjp/foo"); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// The file keeps the issues.
	if got := prs.LoadStore(path).Get("tomhjp/foo"); !slices.Equal(got, want) {
		t.Errorf("after load: got %v, want %v", got, want)
	}

	// A bad list changes nothing.
	if w := post(`{"branch":"tomhjp/foo","repo":"tailscale/gotst","issues":"nope"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not an issue number") {
		t.Errorf("bad list: status %d: %s", w.Code, w.Body)
	}
	if got := branchIssues.Get("tomhjp/foo"); !slices.Equal(got, want) {
		t.Errorf("after bad list: got %v, want %v", got, want)
	}

	// A rename of the branch keeps its issues.
	if err := branchIssues.Rename("tomhjp/foo", "tomhjp/bar"); err != nil {
		t.Fatal(err)
	}
	if got := branchIssues.Get("tomhjp/bar"); !slices.Equal(got, want) {
		t.Errorf("after rename: got %v, want %v", got, want)
	}

	// An empty list removes the issues.
	if w := post(`{"branch":"tomhjp/bar","repo":"tailscale/gotst","issues":""}`); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := prs.LoadStore(path).Get("tomhjp/bar"); len(got) != 0 {
		t.Errorf("after clear: got %v", got)
	}
}
