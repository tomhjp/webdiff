package wdd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// workingID is the id of the working tree in a selection.
const workingID = "working"

// maxDiffFiles is the largest number of files that a diff view renders.
const maxDiffFiles = 500

// branchCommit is a first-parent commit of the branch.
type branchCommit struct {
	sha     string
	subject string
	summary *hubv1.Summary
}

func (s *Server) SaveSelection(ctx context.Context, req *connect.Request[hubv1.SaveSelectionRequest]) (*connect.Response[hubv1.SaveSelectionResponse], error) {
	if _, err := sandboxRef(req.Msg.GetRef()); err != nil {
		return nil, err
	}
	excluded := req.Msg.GetSelection().GetExcluded()
	for _, id := range excluded {
		if id != workingID && !shaPattern.MatchString(id) {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("bad change %q", id))
		}
	}
	key := refKey(req.Msg.GetRef())
	if err := s.state.update(func(d *stateData) {
		if len(excluded) == 0 {
			delete(d.Selections, key)
			return
		}
		if d.Selections == nil {
			d.Selections = map[string][]string{}
		}
		d.Selections[key] = slices.Clone(excluded)
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.SaveSelectionResponse{}), nil
}

// checkout returns the checkout ref from the list of the sandbox.
func (s *Server) checkout(ctx context.Context, ref *hubv1.CheckoutRef) (*sandboxv1.Checkout, error) {
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return nil, err
	}
	for _, c := range list.GetCheckouts() {
		if r, ok := hubRef(c.GetRef()); ok && r.GetKind() == ref.GetKind() && r.GetName() == ref.GetName() {
			return c, nil
		}
	}
	return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no checkout %s", refKey(ref)))
}

func (s *Server) GetDiff(ctx context.Context, req *connect.Request[hubv1.GetDiffRequest]) (*connect.Response[hubv1.GetDiffResponse], error) {
	msg := req.Msg
	ref := msg.GetRef()
	if _, err := sandboxRef(ref); err != nil {
		return nil, err
	}
	co, err := s.checkout(ctx, ref)
	if err != nil {
		return nil, err
	}
	info, err := call(ctx, s.sandbox.GetInfo, &sandboxv1.GetInfoRequest{})
	if err != nil {
		return nil, err
	}
	refs, err := s.snapshotAndFetch(ctx, ref)
	if err != nil {
		return nil, err
	}
	m := refs.mirror

	// The merge base and the commits of the branch, as the sandbox
	// computes them today, but from the objects in the mirror.
	base := refs.head
	if refs.main != "" {
		if mb, err := s.runGit(ctx, m, nil, nil, "merge-base", refs.head, refs.main); err == nil && shaPattern.MatchString(mb) {
			base = mb
		}
	}
	commits, err := s.branchCommits(ctx, m, base, refs.head)
	if err != nil {
		return nil, err
	}
	workingStat, workingChanged, err := s.workingStat(ctx, m, refs)
	if err != nil {
		return nil, err
	}

	view := &hubv1.DiffView{
		HeadSha:      refs.head,
		SnapshotSha:  refs.snapshot,
		FullContext:  msg.GetFullContext(),
		Agents:       info.GetAgents(),
		BranchPrefix: visibleText(info.GetBranchPrefix()),
	}
	selected, commitView, err := selectedChanges(msg, commits, s.savedSelection(ref))
	if err != nil && msg.GetCommitSha() == "" {
		// The selection does not work any more: show all changes, tell
		// why, and forget the saved selection.
		view.SelectionReset = err.Error()
		selected = allChanges(commits)
		err = nil
		_ = s.state.update(func(d *stateData) {
			delete(d.Selections, refKey(ref))
		})
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	view.CommitSha = commitView

	for _, c := range commits {
		view.Choices = append(view.Choices, &hubv1.ChangeChoice{
			Id:       c.sha,
			Label:    c.sha[:12] + " " + visibleText(c.subject),
			Summary:  c.summary,
			Selected: selected[c.sha],
			Enabled:  true,
			Current:  c.sha == commitView,
		})
	}
	view.Choices = append(view.Choices, &hubv1.ChangeChoice{
		Id:       workingID,
		Label:    "working tree",
		Summary:  workingStat,
		Selected: selected[workingID] && workingChanged,
		Enabled:  workingChanged,
	})

	from, target, err := s.selectionTree(ctx, m, commits, selected, refs, workingChanged)
	if err != nil && !errors.Is(err, errEmptySelection) && commitView == "" {
		view.SelectionReset = err.Error()
		selected = allChanges(commits)
		for _, c := range view.Choices {
			c.Selected = c.Enabled
		}
		_ = s.state.update(func(d *stateData) {
			delete(d.Selections, refKey(ref))
		})
		from, target, err = s.selectionTree(ctx, m, commits, selected, refs, workingChanged)
	}
	if err != nil && !errors.Is(err, errEmptySelection) {
		view.EmptyMessage = err.Error()
	}
	view.BaseSha = from

	view.Heading = s.heading(ctx, co, info)
	if from != "" && target != "" {
		if err := s.renderFiles(ctx, m, from, target, refs.snapshot, msg, view); err != nil {
			return nil, err
		}
	}
	if len(view.Files) == 0 && view.EmptyMessage == "" {
		view.EmptyMessage = "No changes selected, or the selected changes are empty."
	}

	// The messages of the selected commits, the oldest first.
	var shas []string
	for _, c := range commits {
		if selected[c.sha] {
			shas = append(shas, c.sha)
		}
	}
	if len(shas) > 0 {
		msgs, err := s.commitMessages(ctx, m, shas)
		if err != nil {
			return nil, err
		}
		view.CommitMessages = msgs
	}
	view.WorkingEntry = commitView == "" && selected[workingID] && workingChanged

	sessions, _ := call(ctx, s.sandbox.ListSessions, &sandboxv1.ListSessionsRequest{})
	view.Session, view.OtherSessions = sessionTarget(sessions.GetPanes(), ref, msg, info)
	view.Github = githubTarget(co, commits, refs.head, view)
	return connect.NewResponse(&hubv1.GetDiffResponse{
		Diff: view,
	}), nil
}

func (s *Server) savedSelection(ref *hubv1.CheckoutRef) []string {
	var out []string
	s.state.read(func(d *stateData) {
		out = slices.Clone(d.Selections[refKey(ref)])
	})
	return out
}

// branchCommits lists the first-parent commits from base to head, the
// oldest first, with their line counts.
func (s *Server) branchCommits(ctx context.Context, m, base, head string) ([]branchCommit, error) {
	if base == head {
		return nil, nil
	}
	out, err := s.runGit(ctx, m, nil, nil, "log", "--first-parent", "--diff-merges=first-parent", "--numstat",
		"--no-ext-diff", "--no-textconv", "--reverse", "--format=%x00%H %s", base+".."+head)
	if err != nil {
		return nil, err
	}
	var commits []branchCommit
	for _, line := range strings.Split(out, "\n") {
		if header, ok := strings.CutPrefix(line, "\x00"); ok {
			sha, subject, _ := strings.Cut(header, " ")
			if !shaPattern.MatchString(sha) {
				return nil, fmt.Errorf("git log: bad SHA %q", sha)
			}
			commits = append(commits, branchCommit{
				sha:     sha,
				subject: subject,
				summary: &hubv1.Summary{},
			})
			continue
		}
		if len(commits) > 0 {
			addNumstat(commits[len(commits)-1].summary, line)
		}
	}
	return commits, nil
}

// addNumstat adds one line of `git diff --numstat` to sum.
func addNumstat(sum *hubv1.Summary, line string) {
	f := strings.SplitN(line, "\t", 3)
	if len(f) != 3 {
		return
	}
	sum.Files++
	if n, err := strconv.Atoi(f[0]); err == nil {
		sum.Insertions += int32(n)
	}
	if n, err := strconv.Atoi(f[1]); err == nil {
		sum.Deletions += int32(n)
	}
}

// workingStat returns the line counts of the working tree changes, and
// whether there are some.
func (s *Server) workingStat(ctx context.Context, m string, refs checkoutRefs) (*hubv1.Summary, bool, error) {
	out, err := s.runGit(ctx, m, nil, nil, "diff", "--numstat", "--no-ext-diff", "--no-textconv", refs.head, refs.snapshot)
	if err != nil {
		return nil, false, err
	}
	sum := &hubv1.Summary{}
	for _, line := range strings.Split(out, "\n") {
		addNumstat(sum, line)
	}
	return sum, sum.Files > 0, nil
}

func allChanges(commits []branchCommit) map[string]bool {
	sel := map[string]bool{
		workingID: true,
	}
	for _, c := range commits {
		sel[c.sha] = true
	}
	return sel
}

// selectedChanges returns the changes that the request selects, and the
// commit of the commit view. A request with no selection uses saved, the
// saved excluded changes.
func selectedChanges(msg *hubv1.GetDiffRequest, commits []branchCommit, saved []string) (map[string]bool, string, error) {
	if sha := msg.GetCommitSha(); sha != "" {
		for _, c := range commits {
			if c.sha == sha {
				return map[string]bool{
					sha: true,
				}, sha, nil
			}
		}
		return nil, "", fmt.Errorf("commit %q is not on this branch", sha)
	}
	excluded := saved
	if sel := msg.GetSelection(); sel != nil {
		excluded = sel.GetExcluded()
	}
	selected := allChanges(commits)
	valid := maps(selected)
	for _, id := range excluded {
		if !valid[id] {
			return nil, "", fmt.Errorf("the excluded commit %.12s is no longer on this branch", id)
		}
		delete(selected, id)
	}
	return selected, "", nil
}

func maps(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// errEmptySelection is the error of a selection with no changes.
var errEmptySelection = errors.New("no changes are selected")

// selectionTree returns the base and the target tree of the diff of the
// selected changes. A selection of a run of commits that ends at the
// last commit, with or without the working tree, or that ends before the
// last commit with no working tree, is a diff of two commits. Any other
// selection applies the patches of the selected changes in a temporary
// index, as the diff page does today. An empty selection has no target.
func (s *Server) selectionTree(ctx context.Context, m string, commits []branchCommit, selected map[string]bool, refs checkoutRefs, workingChanged bool) (from, target string, err error) {
	var chosen []int
	for i, c := range commits {
		if selected[c.sha] {
			chosen = append(chosen, i)
		}
	}
	working := selected[workingID] && workingChanged
	from = refs.head
	if len(chosen) > 0 {
		from = commits[chosen[0]].sha + "^1"
		if out, err := s.runGit(ctx, m, nil, nil, "rev-parse", "--verify", from); err == nil {
			from = out
		} else {
			return "", "", err
		}
	}
	switch {
	case len(chosen) == 0 && !working:
		return from, "", errEmptySelection
	case len(chosen) == 0:
		return from, refs.snapshot, nil
	}
	contiguous := chosen[len(chosen)-1]-chosen[0] == len(chosen)-1
	last := chosen[len(chosen)-1] == len(commits)-1
	switch {
	case contiguous && !working:
		return from, commits[chosen[len(chosen)-1]].sha, nil
	case contiguous && last:
		return from, refs.snapshot, nil
	}

	// Apply the patches in a temporary index. New objects go into the
	// mirror; they are small, and a later gc can remove them.
	dir, err := os.MkdirTemp("", "wdd-selection-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := s.runGit(ctx, m, nil, env, "read-tree", from); err != nil {
		return "", "", err
	}
	apply := func(a, b, label string) error {
		patch, err := s.runGitBytes(ctx, m, nil, nil, "diff", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "--no-color", a, b)
		if err != nil {
			return err
		}
		if len(patch) == 0 {
			return nil
		}
		if _, err := s.runGit(ctx, m, patch, env, "apply", "--cached", "--3way", "--whitespace=nowarn"); err != nil {
			return fmt.Errorf("cannot combine %s with the selected changes; select its prerequisite commits: %w", label, err)
		}
		return nil
	}
	for _, i := range chosen {
		c := commits[i]
		if err := apply(c.sha+"^1", c.sha, c.sha[:12]); err != nil {
			return from, "", err
		}
	}
	if working {
		if err := apply(refs.head, refs.snapshot, "the working tree"); err != nil {
			return from, "", err
		}
	}
	tree, err := s.runGit(ctx, m, nil, env, "write-tree")
	if err != nil {
		return "", "", err
	}
	return from, tree, nil
}

// renderFiles adds the files of the diff from base to target to view.
// With msg.file, it adds only that file, and renders it also if it is
// generated.
func (s *Server) renderFiles(ctx context.Context, m, base, target, snapshot string, msg *hubv1.GetDiffRequest, view *hubv1.DiffView) error {
	files, err := s.changedFiles(ctx, m, base, target)
	if err != nil {
		return err
	}
	if only := msg.GetFile(); only != "" {
		files = slices.DeleteFunc(files, func(f changedFile) bool { return f.path != only })
		if len(files) == 0 {
			return connect.NewError(connect.CodeNotFound, errors.New("the selected changes do not change this file"))
		}
	}
	if len(files) > maxDiffFiles {
		view.EmptyMessage = fmt.Sprintf("The diff has %d files; this view shows the first %d.", len(files), maxDiffFiles)
		files = files[:maxDiffFiles]
	}
	// The numstat reads all the blobs of the diff, so the partial clone
	// fetches the missing blobs in one request, and not one blob at a
	// time.
	stat := &hubv1.Summary{}
	if out, err := s.runGit(ctx, m, nil, nil, "diff", "--numstat", "-M", "--no-ext-diff", "--no-textconv", base, target); err == nil {
		for _, line := range strings.Split(out, "\n") {
			addNumstat(stat, line)
		}
	}
	if view.Heading != nil {
		view.Heading.Stats = stat
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.path)
	}
	onDisk := s.regularFiles(ctx, m, snapshot, paths)
	var generated map[string]bool
	if msg.GetFile() == "" {
		generated = s.generatedFiles(ctx, m, base, target, files)
	}
	cols := int(msg.GetColumns())
	if cols <= 0 {
		cols = 120
	}
	cols = min(max(cols, 40), 400)
	pager := s.pager(ctx, m)
	// Each file takes some git and pager processes, so render them in
	// parallel. The order of the files stays the order of git.
	out := make([]*hubv1.FileDiff, len(files))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(renderParallel)
	for i, f := range files {
		g.Go(func() error {
			var fd *hubv1.FileDiff
			var err error
			if generated[f.path] {
				fd, err = s.generatedFile(gctx, m, base, target, f)
			} else {
				fd, err = s.renderFile(gctx, m, pager, base, target, f, cols, msg.GetFullContext())
			}
			if err != nil {
				return err
			}
			if fd != nil {
				fd.OnDisk = onDisk[f.path]
			}
			out[i] = fd
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, fd := range out {
		if fd != nil {
			view.Files = append(view.Files, fd)
		}
	}
	return nil
}

// renderParallel is the number of files that renderFiles renders at the
// same time.
const renderParallel = 8

// regularFiles returns the files that are regular files in the tree of
// commit, which is the working tree for the snapshot.
func (s *Server) regularFiles(ctx context.Context, m, commit string, files []string) map[string]bool {
	out := map[string]bool{}
	if len(files) == 0 {
		return out
	}
	args := append([]string{"ls-tree", "-z", "--full-tree", commit, "--"}, files...)
	b, err := s.runGitBytes(ctx, m, nil, []string{"GIT_NO_LAZY_FETCH=1"}, args...)
	if err != nil {
		return out
	}
	for _, entry := range strings.Split(string(b), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		if mode, _, _ := strings.Cut(meta, " "); mode == "100644" || mode == "100755" {
			out[path] = true
		}
	}
	return out
}

// commitMessages returns the messages of shas, in that order.
func (s *Server) commitMessages(ctx context.Context, m string, shas []string) ([]*hubv1.CommitMessage, error) {
	args := []string{"log", "--no-walk=unsorted", "--format=%H%x00%an%x00%at%x00%B%x1e"}
	out, err := s.runGit(ctx, m, nil, nil, append(args, shas...)...)
	if err != nil {
		return nil, err
	}
	var msgs []*hubv1.CommitMessage
	for _, record := range strings.Split(out, "\x1e") {
		record = strings.TrimLeft(record, "\n")
		if record == "" {
			continue
		}
		f := strings.SplitN(record, "\x00", 4)
		if len(f) != 4 {
			return nil, errors.New("git log: bad output")
		}
		at, _ := strconv.ParseInt(f[2], 10, 64)
		msgs = append(msgs, &hubv1.CommitMessage{
			Sha:      f[0],
			Author:   visibleText(f[1]),
			Date:     timestamppb.New(time.Unix(at, 0)),
			Body:     strings.TrimRight(f[3], "\n"),
			Editable: true,
		})
	}
	return msgs, nil
}

// heading returns the heading of a checkout.
func (s *Server) heading(ctx context.Context, co *sandboxv1.Checkout, info *sandboxv1.GetInfoResponse) *hubv1.Heading {
	ref, _ := hubRef(co.GetRef())
	title := co.GetRef().GetName()
	if co.GetRef().GetKind() == sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE && co.GetParentRepo() != "" {
		title = co.GetParentRepo()
	}
	return &hubv1.Heading{
		Ref:         ref,
		Title:       visibleText(title),
		Path:        co.GetPath(),
		DisplayPath: visibleText(tildePath(co.GetPath(), info.GetHomeDir())),
		Branch:      visibleText(co.GetBranch()),
		PullRequest: s.pullRequest(ctx, co),
	}
}

// tildePath shows home as "~".
func tildePath(dir, home string) string {
	if home == "" {
		return dir
	}
	if dir == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(dir, home+"/"); ok {
		return "~/" + rest
	}
	return dir
}

// sessionTarget returns the session that the diff view sends comments
// to, and the other running sessions of the checkout.
func sessionTarget(panes []*sandboxv1.Pane, ref *hubv1.CheckoutRef, msg *hubv1.GetDiffRequest, info *sandboxv1.GetInfoResponse) (*hubv1.SessionTarget, []*hubv1.SessionRow) {
	n := msg.GetN()
	if n < 1 {
		n = 1
	}
	agent := msg.GetAgent()
	if !slices.Contains(info.GetAgents(), agent) {
		agent = info.GetDefaultAgent()
	}
	t := &hubv1.SessionTarget{
		N: n,
	}
	var others []*hubv1.SessionRow
	for _, p := range panes {
		r, ok := hubRef(p.GetRef())
		if !p.GetManaged() || !ok || r.GetKind() != ref.GetKind() || r.GetName() != ref.GetName() {
			continue
		}
		if p.GetN() == n {
			t.Running = true
			t.PaneId = p.GetId()
			if p.GetAgent() != "" {
				agent = p.GetAgent()
			}
			continue
		}
		others = append(others, &hubv1.SessionRow{
			Session:     p.GetSession(),
			Label:       p.GetSession(),
			PaneId:      p.GetId(),
			Description: visibleText(p.GetCommand()),
			Agent:       visibleText(p.GetAgent()),
			LastUsed:    p.GetLastUsed(),
			Spinning:    p.GetSpinning(),
			Managed:     true,
			Ref:         ref,
			N:           p.GetN(),
			Tag:         sessionTag(p.GetN()),
		})
	}
	t.Agent = visibleText(agent)
	t.Label = t.Agent
	if tag := sessionTag(n); tag != "" {
		t.Label += " " + tag
	}
	return t, others
}

func sessionTag(n int32) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprintf("#%d", n)
}

// githubRemoteRE finds the GitHub repo in a remote URL.
var githubRemoteRE = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/|git://github\.com/)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

// branchRE is the pattern of the branches that aix accepts.
var branchRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]{0,199}$`)

// pathRE is the pattern of the paths that aix accepts.
var pathRE = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]*$`)

// githubRepo returns the GitHub repo of the default remote of co, or "".
func githubRepo(co *sandboxv1.Checkout) string {
	for _, r := range co.GetRemotes() {
		if r.GetName() != co.GetDefaultRemote() {
			continue
		}
		if m := githubRemoteRE.FindStringSubmatch(r.GetFetchUrl()); m != nil {
			return m[1] + "/" + m[2]
		}
	}
	return ""
}

// githubTarget returns what aix needs for a push or a review, or nil.
func githubTarget(co *sandboxv1.Checkout, commits []branchCommit, head string, view *hubv1.DiffView) *hubv1.GitHubTarget {
	repo := githubRepo(co)
	if repo == "" || len(commits) == 0 || !pathRE.MatchString(co.GetPath()) || strings.Contains(co.GetPath(), "/../") {
		return nil
	}
	branch := co.GetBranch()
	if branch == "HEAD" || branch == co.GetMainBranch() || branch == "main" || branch == "master" || !branchRE.MatchString(branch) {
		branch = ""
	}
	full := view.GetCommitSha() == ""
	for _, c := range view.GetChoices() {
		if c.GetId() == workingID {
			full = full && !(c.GetSelected() && c.GetEnabled())
		} else {
			full = full && c.GetSelected()
		}
	}
	return &hubv1.GitHubTarget{
		Repo:     repo,
		Branch:   branch,
		HeadSha:  head,
		Dir:      co.GetPath(),
		FullView: full,
	}
}
