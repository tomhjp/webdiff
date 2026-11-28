package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// ghProgram is the GitHub CLI that the client uses to post reviews.
// Tests change it.
var ghProgram = "gh"

// gitHubCommentsRequest is a request to send the review comments of
// the diff page to a pull request on GitHub, in place of the agent. The
// diff page gives it to the review page of the actions server (see
// actionsServer.reviewPage). It comes from the sandbox, so the user
// checks it on that page before the post.
type gitHubCommentsRequest struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Head is the SHA of HEAD that the diff page showed. The head of
	// the pull request must be this commit, so that the line numbers
	// of the comments agree with GitHub.
	Head string `json:"head"`
	// PR is the number of the pull request. 0 tells the client to find
	// the open pull request that has Head as its head.
	PR int `json:"pr"`
	// Pending tells the client to make a pending review, which the
	// user submits on GitHub. Else the client submits the review as a
	// comment.
	Pending  bool      `json:"pending"`
	Comments []Comment `json:"comments"`
}

// gitHubCommentsResponse is the result of postReview.
type gitHubCommentsResponse struct {
	Repo string `json:"repo"`
	PR   int    `json:"pr"`
	// URL is the GitHub page of the review.
	URL string `json:"url"`
	// Inline is the number of comments on lines of the diff.
	Inline int `json:"inline"`
	// InBody is the number of comments in the body of the review:
	// overall comments, file comments, and comments on lines that
	// GitHub does not show in the diff of the pull request.
	InBody int `json:"inBody"`
}

// gitHubAPI calls the GitHub REST API.
type gitHubAPI interface {
	// call does method on the API path path, for example
	// "repos/o/r/pulls/1". If body is not nil, it is the JSON body of
	// the request. With paginate, call gets all pages. It returns the
	// response body; with paginate, the bodies of all pages one after
	// the other.
	call(ctx context.Context, method, path string, body any, paginate bool) ([]byte, error)
}

// ghCLI is a gitHubAPI that uses "gh api", so it uses the GitHub login
// of the gh CLI on the desktop.
type ghCLI struct{}

func (ghCLI) call(ctx context.Context, method, path string, body any, paginate bool) ([]byte, error) {
	args := []string{"api", "--method", method, "-H", "Accept: application/vnd.github+json"}
	if paginate {
		args = append(args, "--paginate")
	}
	var stdin io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		args = append(args, "--input", "-")
		stdin = bytes.NewReader(b)
	}
	args = append(args, path)
	cmd := exec.CommandContext(ctx, ghProgram, args...)
	cmd.Stdin = stdin
	// Fail, and do not wait for input on the terminal of the client.
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("the GitHub CLI %q is not installed: %w", ghProgram, err)
		}
		return nil, fmt.Errorf("gh api %s %s: %s%s", method, path, strings.TrimSpace(stderr.String()), gitHubErrorDetail(out))
	}
	return out, nil
}

// gitHubErrorDetail returns the details of a GitHub error body, which
// gh writes on stdout, or "" if there are none.
func gitHubErrorDetail(body []byte) string {
	var e struct {
		Errors []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Errors) == 0 {
		return ""
	}
	var msgs []string
	for _, raw := range e.Errors {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			msgs = append(msgs, s)
			continue
		}
		var m struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &m) == nil && m.Message != "" {
			msgs = append(msgs, m.Message)
			continue
		}
		msgs = append(msgs, string(raw))
	}
	return ": " + strings.Join(msgs, "; ")
}

// gitHubPull is the part of a GitHub pull request that postReview uses.
type gitHubPull struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Head    struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// postReview posts the comments of req as one review of a pull
// request of the GitHub repo of src. The repo must be in s.repos.
func (s *githubSender) postReview(ctx context.Context, gh gitHubAPI, src checkout, req gitHubCommentsRequest) (gitHubCommentsResponse, error) {
	if req.Head == "" {
		return gitHubCommentsResponse{}, errors.New("the page has no commits to review")
	}
	var comments []Comment
	for _, c := range req.Comments {
		c.Text = strings.TrimSpace(c.Text)
		if c.Text != "" {
			comments = append(comments, c)
		}
	}
	if len(comments) == 0 {
		return gitHubCommentsResponse{}, errors.New("no comments to send")
	}
	info, err := src.info(ctx)
	if err != nil {
		return gitHubCommentsResponse{}, fmt.Errorf("read the checkout on the sandbox: %w", err)
	}
	repo, err := s.allowedRepo(info.Remote)
	if err != nil {
		return gitHubCommentsResponse{}, err
	}
	pr, err := findPull(ctx, gh, repo, req.Head, req.PR)
	if err != nil {
		return gitHubCommentsResponse{}, err
	}

	filesJSON, err := gh.call(ctx, http.MethodGet, fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100", repo, pr.Number), nil, true)
	if err != nil {
		return gitHubCommentsResponse{}, fmt.Errorf("list the files of pull request #%d: %w", pr.Number, err)
	}
	files, err := parsePullFiles(filesJSON)
	if err != nil {
		return gitHubCommentsResponse{}, fmt.Errorf("list the files of pull request #%d: %w", pr.Number, err)
	}

	review := buildReview(comments, files)
	review.CommitID = pr.Head.SHA
	if !req.Pending {
		review.Event = "COMMENT"
	}
	out, err := gh.call(ctx, http.MethodPost, fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, pr.Number), review, false)
	if err != nil {
		return gitHubCommentsResponse{}, fmt.Errorf("post the review: %w", err)
	}
	var posted struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(out, &posted); err != nil {
		return gitHubCommentsResponse{}, fmt.Errorf("read the review from GitHub: %w", err)
	}
	res := gitHubCommentsResponse{
		Repo:   repo,
		PR:     pr.Number,
		URL:    posted.HTMLURL,
		Inline: len(review.Comments),
		InBody: len(comments) - len(review.Comments),
	}
	if req.Pending || res.URL == "" {
		// The user submits a pending review from the files page.
		res.URL = pr.HTMLURL + "/files"
	}
	return res, nil
}

// findPull returns pull request number of repo, or with number 0, the
// open pull request that has head as its head. The head of the pull
// request must be head.
func findPull(ctx context.Context, gh gitHubAPI, repo, head string, number int) (gitHubPull, error) {
	if number > 0 {
		out, err := gh.call(ctx, http.MethodGet, fmt.Sprintf("repos/%s/pulls/%d", repo, number), nil, false)
		if err != nil {
			return gitHubPull{}, fmt.Errorf("read pull request #%d: %w", number, err)
		}
		var pr gitHubPull
		if err := json.Unmarshal(out, &pr); err != nil {
			return gitHubPull{}, fmt.Errorf("read pull request #%d: %w", number, err)
		}
		if pr.Head.SHA != head {
			return gitHubPull{}, fmt.Errorf("the head of pull request #%d is %s, but the page shows %s; send the branch to GitHub first", number, short(pr.Head.SHA), short(head))
		}
		return pr, nil
	}
	out, err := gh.call(ctx, http.MethodGet, fmt.Sprintf("repos/%s/commits/%s/pulls", repo, head), nil, false)
	if err != nil {
		return gitHubPull{}, fmt.Errorf("find the pull request of %s (send the branch to GitHub first, or type the number of the pull request): %w", short(head), err)
	}
	var prs []gitHubPull
	if err := json.Unmarshal(out, &prs); err != nil {
		return gitHubPull{}, fmt.Errorf("find the pull request of %s: %w", short(head), err)
	}
	for _, pr := range prs {
		if pr.State == "open" && pr.Head.SHA == head {
			return pr, nil
		}
	}
	return gitHubPull{}, fmt.Errorf("no open pull request in %s has %s as its head; send the branch to GitHub and open a pull request first, or type the number of the pull request", repo, short(head))
}

func short(sha string) string {
	return sha[:min(12, len(sha))]
}

// pullFile is a file of a pull request, with the lines that GitHub
// shows in its diff. Review comments can be only on those lines.
type pullFile struct {
	// hunk maps a line number of each side to the index of the hunk
	// that has the line. GitHub accepts a range of lines only if one
	// hunk has all of them.
	left, right map[int]int
}

// parsePullFiles parses the response of the "list pull request files"
// API. With pagination, gh writes the JSON array of each page one
// after the other.
func parsePullFiles(data []byte) (map[string]pullFile, error) {
	files := map[string]pullFile{}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var page []struct {
			Filename string `json:"filename"`
			Patch    string `json:"patch"`
		}
		if err := dec.Decode(&page); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		for _, f := range page {
			files[f.Filename] = parsePatch(f.Patch)
		}
	}
	return files, nil
}

// parsePatch returns the lines of each side that the unified diff
// patch shows. GitHub gives no patch for a binary file or a very
// large diff; then the file has no lines.
func parsePatch(patch string) pullFile {
	f := pullFile{
		left:  map[int]int{},
		right: map[int]int{},
	}
	hunk := -1
	var oldN, newN int
	for line := range strings.Lines(patch) {
		line = strings.TrimRight(line, "\r\n")
		if m := hunkHeaderRE.FindStringSubmatch(line); m != nil {
			hunk++
			oldN, _ = strconv.Atoi(m[1])
			newN, _ = strconv.Atoi(m[2])
			continue
		}
		if hunk < 0 || line == "" {
			continue
		}
		switch line[0] {
		case ' ':
			f.left[oldN] = hunk
			f.right[newN] = hunk
			oldN++
			newN++
		case '-':
			f.left[oldN] = hunk
			oldN++
		case '+':
			f.right[newN] = hunk
			newN++
		}
	}
	return f
}

// gitHubReview is the body of the "create a review for a pull request"
// API.
type gitHubReview struct {
	CommitID string `json:"commit_id,omitempty"`
	Body     string `json:"body,omitempty"`
	// Event is "COMMENT", or "" for a pending review.
	Event    string                `json:"event,omitempty"`
	Comments []gitHubReviewComment `json:"comments"`
}

type gitHubReviewComment struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

// buildReview makes a review from comments. A comment on lines that
// the diff of the pull request shows becomes a comment on those lines.
// The other comments go in the body of the review, with their
// location: overall comments first, then file comments and comments on
// lines that the diff does not show.
func buildReview(comments []Comment, files map[string]pullFile) gitHubReview {
	review := gitHubReview{
		Comments: []gitHubReviewComment{},
	}
	var overall, other []string
	for _, c := range comments {
		if c.File == "" {
			overall = append(overall, c.Text)
			continue
		}
		if rc, ok := inlineComment(c, files[c.File]); ok {
			review.Comments = append(review.Comments, rc)
			continue
		}
		other = append(other, fmt.Sprintf("**`%s`**\n\n%s", commentLocation(c), c.Text))
	}
	review.Body = strings.Join(append(overall, other...), "\n\n")
	return review
}

// commentLocation returns the file and the lines of c, for example
// "a.go:3-5" or "a.go (removed lines 3-5)".
func commentLocation(c Comment) string {
	switch {
	case c.NewLine != "":
		return c.File + ":" + c.NewLine
	case c.OldLine != "":
		return c.File + " (removed lines " + c.OldLine + ")"
	default:
		return c.File
	}
}

// inlineComment returns c as a comment on lines of f. It uses the new
// side of the diff if c has lines on it, else the old side. If the
// diff shows the last line of c but not all of its lines, the comment
// is on the last line, and its body tells the lines.
func inlineComment(c Comment, f pullFile) (gitHubReviewComment, bool) {
	lines, side, hunks := c.NewLine, "RIGHT", f.right
	if lines == "" {
		lines, side, hunks = c.OldLine, "LEFT", f.left
	}
	start, end, ok := parseLineRange(lines)
	if !ok {
		return gitHubReviewComment{}, false
	}
	hunk, ok := hunks[end]
	if !ok {
		return gitHubReviewComment{}, false
	}
	rc := gitHubReviewComment{
		Path: c.File,
		Body: c.Text,
		Line: end,
		Side: side,
	}
	if start == end {
		return rc, true
	}
	if h, ok := hunks[start]; ok && h == hunk {
		rc.StartLine = start
		rc.StartSide = side
		return rc, true
	}
	rc.Body = fmt.Sprintf("Lines %d-%d:\n\n%s", start, end, c.Text)
	return rc, true
}

// parseLineRange parses "n" or "a-b".
func parseLineRange(s string) (start, end int, ok bool) {
	a, b, isRange := strings.Cut(s, "-")
	start, err := strconv.Atoi(a)
	if err != nil || start <= 0 {
		return 0, 0, false
	}
	end = start
	if isRange {
		if end, err = strconv.Atoi(b); err != nil || end < start {
			return 0, 0, false
		}
	}
	return start, end, true
}
