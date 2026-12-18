package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/tomhjp/webdiff/internal/prs"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// The home page shows the GitHub issues of each branch on the line of
// the branch: the issues that the commits of the branch name, then the
// issues that the user wrote (see package prs).

// branchIssues is nil until main loads it. A nil *prs.Store has no
// issues, and it cannot save.
var branchIssues *prs.Store

// targetCommitIssues returns the issues that the commits in the commit
// list of target name, the oldest commit first. A reference with no repo
// has Repo "".
func targetCommitIssues(target repostats.Target) []prs.Issue {
	var out []prs.Issue
	for _, c := range target.CommitList {
		for _, ref := range prs.CommitIssues(strings.Join(c.IssueLines, "\n")) {
			if !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// checkoutRepos keeps the GitHub repo of each checkout directory, or ""
// for a checkout with no GitHub remote.
var checkoutRepos sync.Map // dir → string

// cachedCheckoutRepo returns the GitHub repo ("owner/name") of the
// checkout at dir, or "".
func cachedCheckoutRepo(dir string) string {
	if v, ok := checkoutRepos.Load(dir); ok {
		return v.(string)
	}
	repo := checkoutGitHubRepo(dir)
	checkoutRepos.Store(dir, repo)
	return repo
}

// defaultBranchIssuesPath returns the path of the file of branch
// issues. The file is in the config directory and not in the cache
// directory, because the user wrote its contents.
func defaultBranchIssuesPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = cacheRoot
	}
	return filepath.Join(dir, "webdiff", "branch-issues.json")
}

// groupIssues is the issue data of a branch group on the home page.
type groupIssues struct {
	// Branch is the full name of the branch, or "" for a group that has
	// no branch.
	Branch string
	// Base is the GitHub repo of all the worktrees of the group, or ""
	// if they are not all of one repo.
	Base string
	// Issues are the issues from the commits, then the issues that the
	// user wrote.
	Issues []prs.Issue
	// Manual are the issues that the user wrote.
	Manual []prs.Issue
}

// lookupGroupIssues sets the issue data of each group.
func lookupGroupIssues(groups []branchGroup) {
	for i := range groups {
		g := &groups[i]
		var gi groupIssues
		if len(g.Worktrees) > 0 {
			if b := g.Worktrees[0].Branch; b != "" && b != "HEAD" {
				gi.Branch = b
			}
		}
		for j, target := range g.Worktrees {
			repo := cachedCheckoutRepo(target.Path)
			if j == 0 {
				gi.Base = repo
			} else if repo != gi.Base {
				gi.Base = ""
			}
			for _, ref := range targetCommitIssues(target) {
				if ref, ok := ref.Resolve(repo); ok && !slices.Contains(gi.Issues, ref) {
					gi.Issues = append(gi.Issues, ref)
				}
			}
		}
		if gi.Branch != "" {
			gi.Manual = branchIssues.Get(gi.Branch)
		}
		for _, ref := range gi.Manual {
			if !slices.Contains(gi.Issues, ref) {
				gi.Issues = append(gi.Issues, ref)
			}
		}
		g.Issues = gi
	}
}

// writeGroupIssues emits the issues of a branch group, for the line of
// the branch. If the group has no issues, it emits a button that lets
// the user write them. If the user wrote some, it emits a button to
// change them. app.js does the editing (see setupBranchIssues).
func writeGroupIssues(b *strings.Builder, gi groupIssues) {
	if len(gi.Issues) == 0 && gi.Branch == "" {
		return
	}
	manual := make([]string, len(gi.Manual))
	for i, ref := range gi.Manual {
		manual[i] = ref.Label(gi.Base)
	}
	fmt.Fprintf(b, `<span class="branch-issues" data-branch="%s" data-repo="%s" data-manual="%s">`,
		template.HTMLEscapeString(gi.Branch),
		template.HTMLEscapeString(gi.Base),
		template.HTMLEscapeString(strings.Join(manual, " ")))
	for _, ref := range gi.Issues {
		fmt.Fprintf(b, `<a class="issue-link" href="%s" target="_blank" rel="noopener" title="%s">%s</a>`,
			template.HTMLEscapeString(ref.URL()),
			template.HTMLEscapeString(ref.String()),
			template.HTMLEscapeString(ref.Label(gi.Base)))
	}
	switch {
	case gi.Branch == "":
	case len(gi.Issues) == 0:
		b.WriteString(`<button class="issue-edit issue-add" type="button" title="add the issue numbers of this branch">+ issue</button>`)
	case len(gi.Manual) > 0:
		b.WriteString(`<button class="issue-edit" type="button" title="change the issue numbers of this branch" aria-label="change the issue numbers">✎</button>`)
	}
	b.WriteString(`</span>`)
}

// handleBranchIssues sets the issues that the user wrote for a branch.
// The body is {"branch": ..., "repo": ..., "issues": ...}, where issues
// is the text that the user wrote and repo is the repo of a reference
// with no repo.
func handleBranchIssues(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	var req struct {
		Branch string `json:"branch"`
		Repo   string `json:"repo"`
		Issues string `json:"issues"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad JSON: "+err.Error(), nil)
		return
	}
	if req.Branch == "" {
		writeJSONError(w, http.StatusBadRequest, "no branch", nil)
		return
	}
	if req.Repo != "" {
		if _, err := url.Parse("https://github.com/" + req.Repo); err != nil || !strings.Contains(req.Repo, "/") {
			writeJSONError(w, http.StatusBadRequest, "bad repo", nil)
			return
		}
	}
	refs, err := prs.ParseIssueList(req.Issues, req.Repo)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error(), nil)
		return
	}
	if err := branchIssues.Set(req.Branch, refs); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	out := make([]string, len(refs))
	for i, ref := range refs {
		out[i] = ref.String()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issues": out,
	})
}
