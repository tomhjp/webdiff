package wdd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"github.com/tomhjp/webdiff/internal/prs"
)

// The pull request and the issues of each branch (package prs). wdd
// asks maintner and GitHub with no credentials (D6). The facts that
// select what it asks about come from the sandbox: the GitHub repo of
// the default remote, the branch, its commit, and the commit messages.
// They only select a repo and a branch on the hosts of the config of
// wdd. The issues that the user wrote are on wdd.

// branchIssuesFile is the file of the branch issues in the data dir.
const branchIssuesFile = "branch-issues.json"

// openBranchIssues loads the branch issues of the user. If wdd has no
// file yet and importPath is a file, it starts with a copy of that
// file: the branch issues of the webdiff of before the split.
func openBranchIssues(dataDir, importPath string) (*prs.Store, error) {
	path := dataDir + "/" + branchIssuesFile
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && importPath != "" {
		old := prs.LoadStore(importPath)
		st := prs.LoadStore(path)
		for _, branch := range old.Branches() {
			if err := st.Set(branch, old.Get(branch)); err != nil {
				return nil, fmt.Errorf("import the branch issues: %w", err)
			}
		}
		return st, nil
	}
	return prs.LoadStore(path), nil
}

// prQuery returns the query of the pull request of the branch of co.
func prQuery(co *sandboxv1.Checkout) prs.Query {
	q := prs.Query{
		Repo:    prRepo(co),
		Branch:  co.GetBranch(),
		HeadSHA: co.GetHeadSha(),
	}
	if !shaPattern.MatchString(q.HeadSHA) {
		q.HeadSHA = ""
	}
	for _, c := range co.GetCommits() {
		if t := c.GetCommitted().AsTime(); c.GetCommitted() != nil && t.After(q.LastCommit) && t.Before(time.Now().Add(time.Hour)) {
			q.LastCommit = t
		}
	}
	return q
}

// prRepo returns the GitHub repo ("owner/name") of the default remote
// of co, or "". As in the webdiff of today, a URL of a mirror or a proxy
// of GitHub also gives the repo: wdd uses only the name, with the hosts
// of its config.
func prRepo(co *sandboxv1.Checkout) string {
	for _, r := range co.GetRemotes() {
		if r.GetName() != co.GetDefaultRemote() {
			continue
		}
		if repo, err := prs.GitHubRepo(r.GetFetchUrl()); err == nil {
			return repo
		}
	}
	return ""
}

// hubPR converts a pull request of the tracker.
func hubPR(pr *prs.PR) *hubv1.PullRequest {
	if pr == nil {
		return nil
	}
	out := &hubv1.PullRequest{
		Repo:   pr.Repo,
		Number: pr.Number,
		Title:  visibleText(pr.Title),
	}
	switch {
	case pr.State == "MERGED":
		out.State = hubv1.PullRequestState_PULL_REQUEST_STATE_MERGED
	case pr.State == "CLOSED":
		out.State = hubv1.PullRequestState_PULL_REQUEST_STATE_CLOSED
	case pr.Draft:
		out.State = hubv1.PullRequestState_PULL_REQUEST_STATE_DRAFT
	case pr.State == "OPEN":
		out.State = hubv1.PullRequestState_PULL_REQUEST_STATE_OPEN
	}
	switch {
	case pr.ReviewUnknown:
	case pr.Approved:
		out.Review = hubv1.ReviewState_REVIEW_STATE_APPROVED
	case pr.ChangesRequested:
		out.Review = hubv1.ReviewState_REVIEW_STATE_CHANGES_REQUESTED
	default:
		out.Review = hubv1.ReviewState_REVIEW_STATE_PENDING
	}
	return out
}

// pullRequest returns the pull request of the branch of co, or nil.
func (s *Server) pullRequest(ctx context.Context, co *sandboxv1.Checkout) *hubv1.PullRequest {
	return hubPR(s.prs.LookupOne(ctx, prQuery(co)))
}

// hubIssue converts an issue for a line about the repo base.
func hubIssue(r prs.Issue, base string) *hubv1.Issue {
	return &hubv1.Issue{
		Repo:   r.Repo,
		Number: int32(r.Number),
		Label:  r.Label(base),
	}
}

// addGroupPRs sets the pull requests and the issues of the branch groups
// of h. byRef has the checkout of each worktree row.
func (s *Server) addGroupPRs(ctx context.Context, h *hubv1.Home, byRef map[string]*sandboxv1.Checkout) {
	var queries []prs.Query
	for _, g := range h.GetWorktreeGroups() {
		for _, row := range g.GetWorktrees() {
			queries = append(queries, prQuery(byRef[refKey(row.GetRef())]))
		}
	}
	found := s.prs.Lookup(ctx, queries)
	for _, g := range h.GetWorktreeGroups() {
		gi := &hubv1.BranchIssues{}
		var refs []prs.Issue
		for j, row := range g.GetWorktrees() {
			if pr := found[0]; pr != nil {
				g.PullRequests = append(g.PullRequests, hubPR(pr))
			}
			found = found[1:]
			co := byRef[refKey(row.GetRef())]
			if j == 0 {
				if b := co.GetBranch(); b != "" && b != "HEAD" {
					gi.Branch = b
				}
			}
			repo := prRepo(co)
			if j == 0 {
				gi.BaseRepo = repo
			} else if repo != gi.BaseRepo {
				gi.BaseRepo = ""
			}
			for _, c := range co.GetCommits() {
				for _, ref := range prs.CommitIssues(strings.Join(c.GetIssueLines(), "\n")) {
					if ref, ok := ref.Resolve(repo); ok && !slices.Contains(refs, ref) {
						refs = append(refs, ref)
					}
				}
			}
		}
		var manual []prs.Issue
		if gi.Branch != "" {
			manual = s.issues.Get(gi.Branch)
		}
		for _, ref := range manual {
			gi.Manual = append(gi.Manual, hubIssue(ref, gi.BaseRepo))
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
		for _, ref := range refs {
			gi.Issues = append(gi.Issues, hubIssue(ref, gi.BaseRepo))
		}
		gi.Branch = visibleText(gi.Branch)
		g.Issues = gi
	}
}

func (s *Server) SetBranchIssues(ctx context.Context, req *connect.Request[hubv1.SetBranchIssuesRequest]) (*connect.Response[hubv1.SetBranchIssuesResponse], error) {
	m := req.Msg
	if m.GetBranch() == "" || len(m.GetBranch()) > 200 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad branch"))
	}
	if r := m.GetRepo(); r != "" && !strings.Contains(r, "/") {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad repo"))
	}
	refs, err := prs.ParseIssueList(m.GetIssues(), m.GetRepo())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err := s.issues.Set(m.GetBranch(), refs); err != nil {
		return nil, err
	}
	s.events.publish(homeChanged())
	resp := &hubv1.SetBranchIssuesResponse{}
	for _, ref := range refs {
		resp.Issues = append(resp.Issues, hubIssue(ref, m.GetRepo()))
	}
	return connect.NewResponse(resp), nil
}
