package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// reviewComment is a review comment of a checkout, from ListComments of
// wdd, or from /api/review/list on the sandbox. Its text can come from
// the sandbox, so aix shows all of it before the post.
type reviewComment struct {
	ID string `json:"id"`
	// File is "" for an overall comment. OldLine and NewLine are "",
	// "n", or "a-b". Both are "" for a file comment.
	File    string `json:"file"`
	OldLine string `json:"oldLine"`
	NewLine string `json:"newLine"`
	Text    string `json:"text"`
	// Author is the agent that wrote the comment, or "" for a comment
	// of the user, as the sandbox tells it.
	Author string `json:"author"`
	// Outdated tells that HEAD changed after the comment was written.
	Outdated bool `json:"outdated"`
}

const maxComments = 500

// reviewPlan is what aix review shows before the post. Text from the
// sandbox is cleaned.
type reviewPlan struct {
	Repo     string        `json:"repo"`
	PR       int           `json:"pr"`
	Title    string        `json:"title"`
	Head     string        `json:"head"`
	Comments []planComment `json:"comments"`
	Inline   int           `json:"inline"`
	InBody   int           `json:"inBody"`
	Outdated int           `json:"outdated"`
}

type planComment struct {
	Location string `json:"location"`
	Author   string `json:"author"`
	Text     string `json:"text"`
	Outdated bool   `json:"outdated"`
}

// cmdReview posts the review comments of the checkout dir on the
// sandbox as a pending review of a pull request of repo. The user
// submits the review on GitHub. With no pr, it uses the open pull
// request whose head is HEAD of dir. After the post, it deletes the
// posted comments on the sandbox.
func cmdReview(cfg *config, args []string) error {
	if len(args) != 2 && len(args) != 3 {
		return errors.New("usage: aix review <owner/name> <dir> [<pr>]")
	}
	repo, err := cfg.checkRepo(args[0])
	if err != nil {
		return err
	}
	dir := args[1]
	if err := checkPath(dir); err != nil {
		return err
	}
	pr := ""
	if len(args) == 3 {
		if pr = args[2]; !prRE.MatchString(pr) {
			return fmt.Errorf("bad pull request number %q", pr)
		}
	}
	var list struct {
		Head     string          `json:"head"`
		HeadSHA  string          `json:"headSha"`
		Comments []reviewComment `json:"comments"`
	}
	if cfg.hub != "" {
		// wdd has the drafts of the user and the comments of agents.
		if err := hubAPI(cfg, "ListComments", map[string]any{"path": dir}, &list); err != nil {
			return err
		}
		list.Head = list.HeadSHA
	} else if err := sandboxAPI(cfg, "/api/review/list", url.Values{"path": {dir}}, nil, &list); err != nil {
		return err
	}
	if !shaRE.MatchString(list.Head) {
		return fmt.Errorf("the sandbox did not report HEAD of %s", dir)
	}
	var comments []reviewComment
	for _, c := range list.Comments {
		if c.Text = strings.TrimSpace(c.Text); c.Text != "" {
			comments = append(comments, c)
		}
	}
	if len(comments) == 0 {
		return fmt.Errorf("%s has no review comments", dir)
	}
	if len(comments) > maxComments {
		return fmt.Errorf("%s has %d review comments; the limit is %d", dir, len(comments), maxComments)
	}
	pull, err := findPull(repo, list.Head, pr)
	if err != nil {
		return err
	}
	filesJSON, err := ghAPI("GET", fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100", repo, pull.Number), nil, true)
	if err != nil {
		return err
	}
	files, err := parsePullFiles(filesJSON)
	if err != nil {
		return err
	}
	review := buildReview(comments, files)
	review.CommitID = pull.Head.SHA

	plan := reviewPlan{
		Repo:   repo,
		PR:     pull.Number,
		Title:  cleanLine(pull.Title),
		Head:   pull.Head.SHA,
		Inline: len(review.Comments),
		InBody: len(comments) - len(review.Comments),
	}
	agents := 0
	for _, c := range comments {
		plan.Comments = append(plan.Comments, planComment{
			Location: cleanLine(location(c)),
			Author:   cleanLine(c.Author),
			Text:     clean(c.Text),
			Outdated: c.Outdated,
		})
		if c.Outdated {
			plan.Outdated++
		}
		if c.Author != "" {
			agents++
		}
	}
	err = confirm("post", plan, func() {
		fmt.Printf("Pending review on GitHub\n  repo:    %s\n  pull:    #%d %s\n  commit:  %s\n\n", repo, plan.PR, plan.Title, plan.Head)
		for i, c := range plan.Comments {
			who := ""
			if c.Author != "" {
				who = " (agent " + c.Author + ")"
			}
			if c.Outdated {
				who += " (outdated)"
			}
			fmt.Printf("%d. %s%s\n", i+1, c.Location, who)
			for line := range strings.Lines(c.Text) {
				fmt.Println("     " + strings.TrimRight(line, "\n"))
			}
		}
		if plan.Outdated > 0 {
			fmt.Printf("\nWARNING: HEAD changed after %d of the comments were written, so their lines can be wrong.\n", plan.Outdated)
		}
		fmt.Printf("\n%d comments: %d inline, %d in the body. GitHub shows all of them as yours", len(comments), plan.Inline, plan.InBody)
		if agents > 0 {
			fmt.Printf(", with no mark for the %d that the sandbox says agents wrote", agents)
		}
		fmt.Println(".\nThe review stays pending. Nobody else sees it until you submit it on GitHub.")
	})
	if err != nil {
		return err
	}
	if _, err := ghAPI("POST", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, pull.Number), review, false); err != nil {
		return err
	}
	text := "Posted. Submit it at " + pull.HTMLURL + "/files"
	ids := make([]string, len(comments))
	for i, c := range comments {
		ids[i] = c.ID
	}
	var del struct{}
	if cfg.hub != "" {
		err = hubAPI(cfg, "DeleteComments", map[string]any{"path": dir, "ids": ids}, &del)
	} else {
		err = sandboxAPI(cfg, "/api/review/delete", nil, map[string]any{"path": dir, "ids": ids}, &del)
	}
	if err != nil {
		text += "\nThe posted comments are still on the diff page: " + err.Error()
	}
	return done(map[string]any{
		"repo": repo,
		"pr":   pull.Number,
		"url":  pull.HTMLURL + "/files",
	}, text)
}

// ghProgram is the GitHub CLI. Tests change it.
var ghProgram = "gh"

// ghAPI calls the GitHub REST API with "gh api", so it uses the GitHub
// login of gh on the laptop. With paginate, it returns the JSON of all
// pages one after the other.
func ghAPI(method, path string, body any, paginate bool) ([]byte, error) {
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
	cmd := exec.Command(ghProgram, append(args, path)...)
	cmd.Stdin = stdin
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	var stderr capBuffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh api %s %s: %v: %s %s", method, path, err, strings.TrimSpace(stderr.String()), out)
	}
	return out, nil
}

// pull is the part of a GitHub pull request that aix uses.
type pull struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Head    struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// findPull returns pull request number of repo, or with no number, the
// open pull request whose head is head. The head of the pull request
// must be head.
func findPull(repo, head, number string) (pull, error) {
	if number != "" {
		out, err := ghAPI("GET", fmt.Sprintf("repos/%s/pulls/%s", repo, number), nil, false)
		if err != nil {
			return pull{}, err
		}
		var p pull
		if err := json.Unmarshal(out, &p); err != nil {
			return pull{}, err
		}
		if p.Head.SHA != head {
			return pull{}, fmt.Errorf("the head of pull request #%d is %.12s, but the comments are on %.12s; push the branch first", p.Number, p.Head.SHA, head)
		}
		return p, nil
	}
	out, err := ghAPI("GET", fmt.Sprintf("repos/%s/commits/%s/pulls", repo, head), nil, false)
	if err != nil {
		return pull{}, err
	}
	var ps []pull
	if err := json.Unmarshal(out, &ps); err != nil {
		return pull{}, err
	}
	for _, p := range ps {
		if p.State == "open" && p.Head.SHA == head {
			return p, nil
		}
	}
	return pull{}, fmt.Errorf("no open pull request of %s has the head %.12s; push the branch and open a pull request first, or give its number", repo, head)
}

// pullFile has the lines of each side that the diff of a pull request
// shows, with the index of the hunk of each line. A review comment can
// be only on those lines, and a range of lines must be in one hunk.
type pullFile struct {
	left, right map[int]int
}

// parsePullFiles parses the pages of the "list pull request files" API.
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

var hunkRE = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parsePatch returns the lines that the unified diff patch shows.
func parsePatch(patch string) pullFile {
	f := pullFile{
		left:  map[int]int{},
		right: map[int]int{},
	}
	hunk, oldN, newN := -1, 0, 0
	for line := range strings.Lines(patch) {
		line = strings.TrimRight(line, "\r\n")
		if m := hunkRE.FindStringSubmatch(line); m != nil {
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
			f.left[oldN], f.right[newN] = hunk, hunk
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

// review is the body of the "create a review for a pull request" API.
// With no event, the review is pending.
type review struct {
	CommitID string          `json:"commit_id,omitempty"`
	Body     string          `json:"body,omitempty"`
	Comments []inlineComment `json:"comments"`
}

type inlineComment struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

// buildReview puts each comment on lines that the diff of the pull
// request shows on those lines. The other comments go in the body,
// with their location: overall comments first.
func buildReview(comments []reviewComment, files map[string]pullFile) review {
	r := review{
		Comments: []inlineComment{},
	}
	var overall, other []string
	for _, c := range comments {
		if c.File == "" {
			overall = append(overall, c.Text)
		} else if ic, ok := inline(c, files[c.File]); ok {
			r.Comments = append(r.Comments, ic)
		} else {
			other = append(other, fmt.Sprintf("**`%s`**\n\n%s", location(c), c.Text))
		}
	}
	r.Body = strings.Join(append(overall, other...), "\n\n")
	return r
}

// location returns the file and the lines of c, for example "a.go:3-5"
// or "a.go (removed lines 3-5)".
func location(c reviewComment) string {
	switch {
	case c.File == "":
		return "(overall)"
	case c.NewLine != "":
		return c.File + ":" + c.NewLine
	case c.OldLine != "":
		return c.File + " (removed lines " + c.OldLine + ")"
	}
	return c.File
}

// inline returns c as a comment on lines of f. It uses the new side if
// c has lines on it. If f shows the last line of c but not all of its
// lines, the comment is on the last line, and its body tells the lines.
func inline(c reviewComment, f pullFile) (inlineComment, bool) {
	lines, side, hunks := c.NewLine, "RIGHT", f.right
	if lines == "" {
		lines, side, hunks = c.OldLine, "LEFT", f.left
	}
	a, b, isRange := strings.Cut(lines, "-")
	start, err := strconv.Atoi(a)
	if err != nil || start <= 0 {
		return inlineComment{}, false
	}
	end := start
	if isRange {
		if end, err = strconv.Atoi(b); err != nil || end < start {
			return inlineComment{}, false
		}
	}
	hunk, ok := hunks[end]
	if !ok {
		return inlineComment{}, false
	}
	ic := inlineComment{
		Path: c.File,
		Body: c.Text,
		Line: end,
		Side: side,
	}
	if start == end {
		return ic, true
	}
	if h, ok := hunks[start]; ok && h == hunk {
		ic.StartLine, ic.StartSide = start, side
		return ic, true
	}
	ic.Body = fmt.Sprintf("Lines %d-%d:\n\n%s", start, end, c.Text)
	return ic, true
}
