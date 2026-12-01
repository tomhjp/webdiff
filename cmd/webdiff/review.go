package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Review comments.
//
// The review comments of a checkout are kept on the sandbox, in one file
// for each checkout: the comments that the user writes on the diff page
// (with no author), and the comments that agents add with
// /api/review/add (with the name of the agent). Thus all browsers show
// the same comments, and aix on the laptop reads them with
// /api/review/list. The user sends, edits, or deletes all comments in
// the same way. The agent cannot send comments anywhere: only the user
// can send them to an agent session or, with aix, to GitHub.
//
// The author is what the sandbox tells. The sandbox is not trusted, so
// the author is only information.

// reviewRoot is the directory of the review comment files. main sets
// it.
var reviewRoot string

// reviewMu serializes the reads and writes of the review files.
var reviewMu sync.Mutex

// reviewComment is one review comment from an agent.
type reviewComment struct {
	ID string `json:"id"`
	// File, OldLine, NewLine and Text are as in Comment. File is ""
	// for an overall comment. OldLine and NewLine are "" for a file
	// comment.
	File    string `json:"file"`
	OldLine string `json:"oldLine"`
	NewLine string `json:"newLine"`
	Text    string `json:"text"`
	// Author is the name of the agent, for example "pi".
	Author string `json:"author"`
	// Head is the SHA of HEAD when the agent added the comment.
	Head    string    `json:"head"`
	Created time.Time `json:"created"`
	// Outdated tells that HEAD is not Head now, so the lines can be
	// wrong. Only list responses set it.
	Outdated bool `json:"outdated"`
}

const (
	maxReviewComments    = 500
	maxReviewCommentText = 20000
)

func registerReviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/review/list", handleReviewList)
	mux.HandleFunc("/api/review/add", handleReviewAdd)
	mux.HandleFunc("/api/review/delete", handleReviewDelete)
	mux.HandleFunc("/api/review/diff", handleReviewDiff)
	mux.HandleFunc("/api/review/save", handleReviewSave)
}

// reviewFile returns the path of the review file of ref.
func reviewFile(ref repoRef) string {
	return filepath.Join(reviewRoot, ref.kind+"-"+ref.name+".json")
}

// loadReview returns the review comments of ref. The caller must hold
// reviewMu.
func loadReview(ref repoRef) ([]reviewComment, error) {
	data, err := os.ReadFile(reviewFile(ref))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cs []reviewComment
	if err := json.Unmarshal(data, &cs); err != nil {
		return nil, fmt.Errorf("read %s: %w", reviewFile(ref), err)
	}
	return cs, nil
}

// saveReview writes the review comments of ref. The caller must hold
// reviewMu.
func saveReview(ref repoRef, cs []reviewComment) error {
	path := reviewFile(ref)
	if len(cs) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(cs, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".review-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// reviewTarget finds the checkout of a review request. repo is the URL
// path of the diff page, for example "/worktrees/corp-fix/". path is a
// directory in the checkout. One of them must be set.
func reviewTarget(repo, path string) (repoRef, error) {
	repo, path = strings.TrimSpace(repo), strings.TrimSpace(path)
	switch {
	case repo != "":
		ref, ok := resolveRepoRef(repo)
		if !ok {
			return repoRef{}, fmt.Errorf("unknown repo %q", repo)
		}
		return ref, nil
	case path != "":
		return refForDir(path)
	default:
		return repoRef{}, errors.New("set repo (the URL path of the diff page) or path (a directory in the checkout)")
	}
}

// refForDir returns the repo or managed worktree that has the
// directory dir.
func refForDir(dir string) (repoRef, error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return repoRef{}, fmt.Errorf("%s is not in a git checkout", dir)
	}
	top := canonicalPath(strings.TrimSpace(string(out)))
	for _, ref := range allManagedRefs() {
		if canonicalPath(ref.abs) == top {
			return ref, nil
		}
	}
	return repoRef{}, fmt.Errorf("webdiff does not serve %s; use a repo in %s or a worktree in %s", top, rootDir, worktreesRoot)
}

func canonicalPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// checkoutHead returns the SHA of HEAD of repo, or "".
func checkoutHead(ctx context.Context, repo string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "-q", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func handleReviewList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	ref, err := reviewTarget(r.URL.Query().Get("repo"), r.URL.Query().Get("path"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error(), nil)
		return
	}
	reviewMu.Lock()
	cs, err := loadReview(ref)
	reviewMu.Unlock()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	head := checkoutHead(r.Context(), ref.abs)
	if cs == nil {
		cs = []reviewComment{}
	}
	for i := range cs {
		cs[i].Outdated = cs[i].Head != head
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":     ref.url,
		"head":     head,
		"comments": cs,
	})
}

// reviewAddRequest is the body of POST /api/review/add.
type reviewAddRequest struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	// Author is the name of the agent. The default is "agent".
	Author string `json:"author"`
	// Head is the SHA of the commit that the agent reviewed. If it is
	// set, HEAD of the checkout must be Head.
	Head     string    `json:"head"`
	Comments []Comment `json:"comments"`
}

// reviewProblem tells why the comment at Index cannot be added.
type reviewProblem struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

var authorRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

// handleReviewAdd adds review comments of an agent. It adds all the
// comments or none: if one comment is not valid, it returns the
// problems and adds nothing.
func handleReviewAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	var req reviewAddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad JSON: "+err.Error(), nil)
		return
	}
	ref, err := reviewTarget(req.Repo, req.Path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error(), nil)
		return
	}
	author := strings.TrimSpace(req.Author)
	if author == "" {
		author = "agent"
	}
	if !authorRE.MatchString(author) {
		writeJSONError(w, http.StatusBadRequest, "author must be a short name: letters, digits, space, '.', '_' or '-'", nil)
		return
	}
	if len(req.Comments) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no comments", nil)
		return
	}
	head := checkoutHead(r.Context(), ref.abs)
	if head == "" {
		writeJSONError(w, http.StatusBadRequest, "the checkout has no commits", nil)
		return
	}
	if req.Head != "" && req.Head != head {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("HEAD is %s, not %s; review the new commits and try again", head, req.Head), map[string]any{
			"head": head,
		})
		return
	}

	lines, err := reviewDiffLines(r.Context(), ref.abs)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "read the diff: "+err.Error(), nil)
		return
	}
	problems := []reviewProblem{}
	for i, c := range req.Comments {
		if err := lines.check(c); err != nil {
			problems = append(problems, reviewProblem{
				Index: i,
				Error: err.Error(),
			})
		}
	}
	if len(problems) > 0 {
		writeJSONError(w, http.StatusBadRequest, "some comments are not valid; nothing was added", map[string]any{
			"problems": problems,
		})
		return
	}

	reviewMu.Lock()
	defer reviewMu.Unlock()
	cs, err := loadReview(ref)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	if len(cs)+len(req.Comments) > maxReviewComments {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("a checkout can have at most %d agent comments", maxReviewComments), nil)
		return
	}
	now := time.Now().UTC()
	ids := make([]string, 0, len(req.Comments))
	for _, c := range req.Comments {
		id := newReviewID()
		ids = append(ids, id)
		cs = append(cs, reviewComment{
			ID:      id,
			File:    c.File,
			OldLine: strings.TrimSpace(c.OldLine),
			NewLine: strings.TrimSpace(c.NewLine),
			Text:    strings.TrimSpace(c.Text),
			Author:  author,
			Head:    head,
			Created: now,
		})
	}
	if err := saveReview(ref, cs); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	go notifyAgentComments(ref)
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":  ref.url,
		"url":   "http://" + r.Host + ref.url,
		"head":  head,
		"ids":   ids,
		"total": len(cs),
	})
}

// handleReviewDelete deletes review comments. The diff page calls it
// when the user deletes or sends a comment, and aix calls it after it
// posts comments to GitHub. An agent can call it to take back its
// comments. With all, it deletes all the comments of agents, but not
// the comments of the user.
func handleReviewDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	var req struct {
		Repo string   `json:"repo"`
		Path string   `json:"path"`
		IDs  []string `json:"ids"`
		// All deletes all the comments of agents.
		All bool `json:"all"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad JSON: "+err.Error(), nil)
		return
	}
	ref, err := reviewTarget(req.Repo, req.Path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error(), nil)
		return
	}
	if !req.All && len(req.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "set ids or all", nil)
		return
	}
	del := map[string]bool{}
	for _, id := range req.IDs {
		del[id] = true
	}
	reviewMu.Lock()
	defer reviewMu.Unlock()
	cs, err := loadReview(ref)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	var keep []reviewComment
	for _, c := range cs {
		if !del[c.ID] && !(req.All && c.Author != "") {
			keep = append(keep, c)
		}
	}
	if err := saveReview(ref, keep); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	go notifyAgentComments(ref)
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": len(cs) - len(keep),
		"total":   len(keep),
	})
}

// handleReviewDiff writes the diff of the default diff page of a
// checkout as text, with the line numbers that review comments use.
// Each line is "<old> <new> <kind> <text>": old is the line number in
// the old file (for oldLine), new is the line number in the new file
// (for newLine), and kind is "+", "-" or " ". A line that is not in one
// side has "." for that side. "..." separates the hunks. The query
// parameter file selects one file.
func handleReviewDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	q := r.URL.Query()
	ref, err := reviewTarget(q.Get("repo"), q.Get("path"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error(), nil)
		return
	}
	set, err := reviewDiffLines(r.Context(), ref.abs)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "read the diff: "+err.Error(), nil)
		return
	}
	files := set.order
	if f := q.Get("file"); f != "" {
		if _, ok := set.lines[f]; !ok {
			writeJSONError(w, http.StatusNotFound, f+" is not a changed file", nil)
			return
		}
		files = []string{f}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s at %s\n", ref.url, checkoutHead(r.Context(), ref.abs))
	b.WriteString("# <oldLine> <newLine> <kind> <text>\n")
	for _, f := range files {
		fmt.Fprintf(&b, "\n=== %s\n", f)
		writeNumberedDiff(&b, set.lines[f])
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(b.String()))
}

// writeNumberedDiff writes lines in the format of handleReviewDiff.
func writeNumberedDiff(b *strings.Builder, lines []diffLine) {
	if len(lines) == 0 {
		b.WriteString("(no text diff)\n")
		return
	}
	num := func(n int) string {
		if n == 0 {
			return "."
		}
		return strconv.Itoa(n)
	}
	prevOld, prevNew := 0, 0
	for i, l := range lines {
		// A gap in both sides is the start of a new hunk.
		if i > 0 && (l.oldLine == 0 || l.oldLine != prevOld+1) && (l.newLine == 0 || l.newLine != prevNew+1) {
			b.WriteString("...\n")
		}
		fmt.Fprintf(b, "%5s %5s %c %s\n", num(l.oldLine), num(l.newLine), l.kind, l.text)
		if l.oldLine != 0 {
			prevOld = l.oldLine
		}
		if l.newLine != 0 {
			prevNew = l.newLine
		}
	}
}

func newReviewID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// diffLineSet is the lines that the default diff page of a checkout
// shows: all the changes, with the normal context.
type diffLineSet struct {
	// order is the changed files, in the order of the diff page.
	order []string
	// files maps each changed file to the line numbers of each side
	// that its diff shows.
	files map[string]diffSides
	// lines maps each changed file to the lines of its diff.
	lines map[string][]diffLine
}

type diffSides struct {
	old, new map[int]bool
}

// reviewDiffLines returns the lines of the default diff page of repo.
func reviewDiffLines(ctx context.Context, repo string) (diffLineSet, error) {
	commits, err := branchCommits(ctx, repo)
	if err != nil {
		return diffLineSet{}, err
	}
	env, base, _, cleanup, err := selectionIndex(ctx, repo, commits, allChanges(commits))
	defer cleanup()
	if err != nil {
		return diffLineSet{}, err
	}
	set := diffLineSet{
		files: map[string]diffSides{},
		lines: map[string][]diffLine{},
	}
	for _, f := range changedFiles(env, repo, base) {
		sides := diffSides{
			old: map[int]bool{},
			new: map[int]bool{},
		}
		canon := canonicalDiff(env, repo, base, f, false)
		set.order = append(set.order, f)
		set.lines[f] = canon
		for _, l := range canon {
			if l.oldLine > 0 {
				sides.old[l.oldLine] = true
			}
			if l.newLine > 0 {
				sides.new[l.newLine] = true
			}
		}
		set.files[f] = sides
	}
	return set, nil
}

// check returns an error if the diff page cannot show c in place.
func (s diffLineSet) check(c Comment) error {
	text := strings.TrimSpace(c.Text)
	if text == "" {
		return errors.New("text is empty")
	}
	if len(text) > maxReviewCommentText {
		return fmt.Errorf("text is longer than %d bytes", maxReviewCommentText)
	}
	if c.File == "" {
		if c.OldLine != "" || c.NewLine != "" {
			return errors.New("an overall comment (no file) cannot have lines")
		}
		return nil
	}
	sides, ok := s.files[c.File]
	if !ok {
		return fmt.Errorf("%s is not a changed file; use the path relative to the top of the checkout, or an overall comment", c.File)
	}
	for _, side := range []struct {
		name  string
		lines string
		set   map[int]bool
	}{
		{"newLine", c.NewLine, sides.new},
		{"oldLine", c.OldLine, sides.old},
	} {
		if strings.TrimSpace(side.lines) == "" {
			continue
		}
		start, end, ok := parseLineRange(strings.TrimSpace(side.lines))
		if !ok {
			return fmt.Errorf("%s %q is not \"n\" or \"a-b\"", side.name, side.lines)
		}
		for _, n := range []int{start, end} {
			if !side.set[n] {
				return fmt.Errorf("%s %d of %s is not in the diff; comment on a line that the diff shows, or make a file comment (no lines) that tells the line", side.name, n, c.File)
			}
		}
	}
	return nil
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

// reviewSaveRequest is the body of POST /api/review/save.
type reviewSaveRequest struct {
	// Repo is the URL path of the diff page.
	Repo string `json:"repo"`
	// ID is the comment to change, or "" for a new comment. A change
	// of a comment of an agent makes it a comment of the user.
	ID string `json:"id"`
	// File, OldLine and NewLine are the location of a new comment. A
	// change keeps the location.
	File    string `json:"file"`
	OldLine string `json:"oldLine"`
	NewLine string `json:"newLine"`
	Text    string `json:"text"`
}

// handleReviewSave adds or changes a review comment of the user. The
// diff page calls it. It returns the comment.
func handleReviewSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed", nil)
		return
	}
	var req reviewSaveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad JSON: "+err.Error(), nil)
		return
	}
	ref, err := reviewTarget(req.Repo, "")
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error(), nil)
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" || len(text) > maxReviewCommentText {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the text must have 1 to %d bytes", maxReviewCommentText), nil)
		return
	}
	for _, l := range []string{req.OldLine, req.NewLine} {
		if l = strings.TrimSpace(l); l != "" {
			if _, _, ok := parseLineRange(l); !ok {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("line %q is not \"n\" or \"a-b\"", l), nil)
				return
			}
		}
	}
	head := checkoutHead(r.Context(), ref.abs)

	reviewMu.Lock()
	defer reviewMu.Unlock()
	cs, err := loadReview(ref)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	var saved reviewComment
	if req.ID != "" {
		i := slices.IndexFunc(cs, func(c reviewComment) bool { return c.ID == req.ID })
		if i < 0 {
			writeJSONError(w, http.StatusNotFound, "no comment "+req.ID, nil)
			return
		}
		cs[i].Text = text
		cs[i].Author = ""
		saved = cs[i]
	} else {
		if len(cs) >= maxReviewComments {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("a checkout can have at most %d comments", maxReviewComments), nil)
			return
		}
		saved = reviewComment{
			ID:      newReviewID(),
			File:    req.File,
			OldLine: strings.TrimSpace(req.OldLine),
			NewLine: strings.TrimSpace(req.NewLine),
			Text:    text,
			Head:    head,
			Created: time.Now().UTC(),
		}
		cs = append(cs, saved)
	}
	if err := saveReview(ref, cs); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	go notifyAgentComments(ref)
	saved.Outdated = saved.Head != head
	writeJSON(w, http.StatusOK, map[string]any{
		"comment": saved,
	})
}
