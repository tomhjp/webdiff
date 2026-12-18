package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1/hubv1alpha1connect"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1/sandboxv1alpha1connect"
	"github.com/tomhjp/webdiff/internal/gitindex"
	"github.com/tomhjp/webdiff/internal/repostats"
	"github.com/tomhjp/webdiff/internal/wdd"
	"github.com/tomhjp/webdiff/internal/wdd/web"
)

// splitEnv is a sandbox with one repo and one worktree, its sandbox
// service, and a wdd that uses it, all in the test process.
type splitEnv struct {
	repo, wt string
	commits  []string // the commits of the worktree branch, the oldest first
	sandbox  sandboxv1alpha1connect.SandboxServiceClient
	hub      hubv1alpha1connect.HubServiceClient
	// web is the base URL of wdd: the web UI and the hub service.
	web string
}

func newSplitEnv(t *testing.T, gitConfig string) *splitEnv {
	t.Helper()
	oldRoot, oldWT, oldStats, oldCache, oldExport, oldIndex, oldMax := rootDir, worktreesRoot, statsManager, cacheRoot, exportRoot, indexCache, maxSnapshotFile
	t.Cleanup(func() {
		rootDir, worktreesRoot, statsManager, cacheRoot, exportRoot, indexCache, maxSnapshotFile = oldRoot, oldWT, oldStats, oldCache, oldExport, oldIndex, oldMax
	})
	rootDir = t.TempDir()
	worktreesRoot = filepath.Join(rootDir, "wt")
	cacheRoot = t.TempDir()
	exportRoot = filepath.Join(cacheRoot, "export")
	indexCache = gitindex.New(filepath.Join(cacheRoot, "repos"))
	maxSnapshotFile = 1000
	for _, d := range []string{worktreesRoot, exportRoot} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	e := &splitEnv{
		repo: filepath.Join(rootDir, "proj"),
		wt:   filepath.Join(worktreesRoot, "proj", "feat"),
	}
	if err := os.Mkdir(e.repo, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		return selectionGit(t, dir, args...)
	}
	git(e.repo, "init", "-q", "-b", "main")
	git(e.repo, "config", "user.name", "Test")
	git(e.repo, "config", "user.email", "test@example.com")
	git(e.repo, "remote", "add", "origin", "https://github.com/tomhjp/proj.git")
	selectionWrite(t, e.repo, "a.txt", "one\ntwo\nthree\n")
	selectionWrite(t, e.repo, ".gitignore", "build/\n")
	git(e.repo, "add", ".")
	git(e.repo, "commit", "-qm", "base")
	git(e.repo, "worktree", "add", "-q", "-b", "tomhjp/feat", e.wt)
	selectionWrite(t, e.wt, "a.txt", "one\ntwo changed\nthree\n")
	git(e.wt, "commit", "-qam", "change two\n\nThe body of the message.")
	e.commits = append(e.commits, git(e.wt, "rev-parse", "HEAD"))
	selectionWrite(t, e.wt, "b.txt", "bee\n")
	git(e.wt, "add", "b.txt")
	git(e.wt, "commit", "-qm", "add b")
	e.commits = append(e.commits, git(e.wt, "rev-parse", "HEAD"))
	// The working tree: a tracked change, a new file, an ignored file,
	// and a new file that is too large for the snapshot.
	selectionWrite(t, e.wt, "a.txt", "one\ntwo changed\nthree\nfour\n")
	selectionWrite(t, e.wt, "b.txt", "bee\nmore\n")
	selectionWrite(t, e.wt, "new.txt", "new\n")
	if err := os.MkdirAll(filepath.Join(e.wt, "build"), 0700); err != nil {
		t.Fatal(err)
	}
	selectionWrite(t, e.wt, "build/out", "ignored\n")
	selectionWrite(t, e.wt, "big.bin", strings.Repeat("x", 2000))

	m, err := repostats.New(repostats.Config{
		RootDir:       rootDir,
		WorktreesRoot: worktreesRoot,
	}, indexCache)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	statsManager = m

	sb := httptest.NewServer(sandboxAPIHandler())
	t.Cleanup(sb.Close)
	e.sandbox = sandboxv1alpha1connect.NewSandboxServiceClient(http.DefaultClient, sb.URL)

	h, err := wdd.New(wdd.Config{
		Sandbox:   sb.URL,
		DataDir:   t.TempDir(),
		GitConfig: gitConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Stop wdd before the sandbox server closes: Close waits for the
	// Watch stream of wdd.
	hubCtx, stopHub := context.WithCancel(ctx)
	t.Cleanup(stopHub)
	go h.Run(hubCtx)
	hubPath, hubHandler := h.Handler()
	handler, err := web.Handler(web.New(web.Config{
		Hub: h,
	}), hubPath, hubHandler, false)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(handler)
	t.Cleanup(hs.Close)
	e.hub = hubv1alpha1connect.NewHubServiceClient(http.DefaultClient, hs.URL)
	e.web = hs.URL
	return e
}

// plainGitConfig returns a git config with no pager.
func plainGitConfig(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(p, []byte("[core]\n\tpager = cat\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

var featRef = &hubv1.CheckoutRef{
	Kind: hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE,
	Name: "proj-feat",
}

func (e *splitEnv) diff(t *testing.T, req *hubv1.GetDiffRequest) *hubv1.DiffView {
	t.Helper()
	if req.Ref == nil {
		req.Ref = featRef
	}
	resp, err := e.hub.GetDiff(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("GetDiff: %v", err)
	}
	return resp.Msg.GetDiff()
}

func fileNames(d *hubv1.DiffView) []string {
	var out []string
	for _, f := range d.GetFiles() {
		out = append(out, f.GetPath())
	}
	return out
}

func lineText(l *hubv1.StyledLine) string {
	var b strings.Builder
	for _, r := range l.GetRuns() {
		b.WriteString(r.GetText())
	}
	return b.String()
}

func TestSplitSnapshot(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()
	ref := &sandboxv1.CheckoutRef{
		Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE,
		Name: "proj-feat",
	}
	before := selectionGit(t, e.wt, "status", "--porcelain")
	snap, err := e.sandbox.Snapshot(ctx, connect.NewRequest(&sandboxv1.SnapshotRequest{
		Ref: ref,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if after := selectionGit(t, e.wt, "status", "--porcelain"); after != before {
		t.Errorf("the snapshot changed the status:\n%s\nto\n%s", before, after)
	}
	s := snap.Msg
	if !strings.HasPrefix(s.GetExportRepo(), "proj-") || !exportNameRE.MatchString(s.GetExportRepo()) || s.GetRefPrefix() != "refs/checkouts/worktrees/proj-feat/" {
		t.Errorf("export %q, prefix %q", s.GetExportRepo(), s.GetRefPrefix())
	}
	if s.GetHeadSha() != e.commits[1] {
		t.Errorf("head %s, want %s", s.GetHeadSha(), e.commits[1])
	}
	if len(s.GetOmitted()) != 1 || s.GetOmitted()[0].GetPath() != "big.bin" || s.GetOmitted()[0].GetSize() != 2000 {
		t.Errorf("omitted %v", s.GetOmitted())
	}
	exp := filepath.Join(exportRoot, s.GetExportRepo()+".git")
	files := selectionGit(t, exp, "ls-tree", "-r", "--name-only", s.GetSnapshotSha())
	if got, want := strings.Fields(files), []string{".gitignore", "a.txt", "b.txt", "new.txt"}; !slices.Equal(got, want) {
		t.Errorf("snapshot files %v, want %v", got, want)
	}
	if refs := selectionGit(t, e.repo, "for-each-ref", "refs/checkouts"); refs != "" {
		t.Errorf("the user repo has export refs: %s", refs)
	}

	// The same working tree gives the same snapshot.
	again, err := e.sandbox.Snapshot(ctx, connect.NewRequest(&sandboxv1.SnapshotRequest{
		Ref: ref,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if again.Msg.GetSnapshotSha() != s.GetSnapshotSha() {
		t.Errorf("a second snapshot is %s, the first %s", again.Msg.GetSnapshotSha(), s.GetSnapshotSha())
	}
}

func TestSplitExportOnlyFetch(t *testing.T) {
	sb := httptest.NewServer(exportHandler())
	defer sb.Close()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/git/proj.git/info/refs?service=git-receive-pack", http.StatusForbidden},
		{"POST", "/git/proj.git/git-receive-pack", http.StatusNotFound},
		{"GET", "/git/proj.git/HEAD", http.StatusNotFound},
		{"GET", "/git/proj.git/objects/info/alternates", http.StatusNotFound},
		{"GET", "/git/../etc.git/info/refs?service=git-upload-pack", http.StatusNotFound},
		{"GET", "/git/.hidden.git/info/refs?service=git-upload-pack", http.StatusNotFound},
	} {
		req, _ := http.NewRequest(tc.method, sb.URL+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s: %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
}

func TestSplitHome(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	resp, err := e.hub.GetHome(context.Background(), connect.NewRequest(&hubv1.GetHomeRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	h := resp.Msg.GetHome()
	if len(h.GetRepos()) != 1 || h.GetRepos()[0].GetName() != "proj" {
		t.Errorf("repos %v", h.GetRepos())
	}
	if len(h.GetWorktreeGroups()) != 1 {
		t.Fatalf("groups %v", h.GetWorktreeGroups())
	}
	g := h.GetWorktreeGroups()[0]
	if g.GetTitle() != "tomhjp/feat" {
		t.Errorf("group title %q", g.GetTitle())
	}
	row := g.GetWorktrees()[0]
	if row.GetLabel() != "proj" || row.GetCommitCount() != 2 || !row.GetDirty() || len(row.GetCommits()) != 2 {
		t.Errorf("row %v", row)
	}
	if row.GetCommits()[0].GetSubject() != "change two" {
		t.Errorf("first commit %v", row.GetCommits()[0])
	}
}

func TestSplitDiff(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))

	// The default: all commits and the working tree.
	d := e.diff(t, &hubv1.GetDiffRequest{})
	if got, want := fileNames(d), []string{"a.txt", "b.txt", "new.txt"}; !slices.Equal(got, want) {
		t.Errorf("files %v, want %v", got, want)
	}
	if d.GetHeadSha() != e.commits[1] || d.GetSnapshotSha() == "" || d.GetSnapshotSha() == d.GetHeadSha() {
		t.Errorf("head %s, snapshot %s", d.GetHeadSha(), d.GetSnapshotSha())
	}
	if len(d.GetChoices()) != 3 || !d.GetChoices()[2].GetEnabled() || d.GetChoices()[2].GetId() != "working" {
		t.Errorf("choices %v", d.GetChoices())
	}
	if hd := d.GetHeading(); hd.GetTitle() != "proj" || hd.GetBranch() != "tomhjp/feat" || hd.GetStats().GetFiles() != 3 {
		t.Errorf("heading %v", hd)
	}
	if g := d.GetGithub(); g.GetRepo() != "tomhjp/proj" || g.GetBranch() != "tomhjp/feat" || g.GetFullView() {
		t.Errorf("github %v", g)
	}
	if len(d.GetCommitMessages()) != 2 || !strings.Contains(d.GetCommitMessages()[0].GetBody(), "The body of the message.") {
		t.Errorf("messages %v", d.GetCommitMessages())
	}
	// The lines of a.txt: the numbers that comments use.
	var a *hubv1.FileDiff
	for _, f := range d.GetFiles() {
		if f.GetPath() == "a.txt" {
			a = f
		}
	}
	type line struct {
		kind     hubv1.DiffLineKind
		old, new int32
		text     string
	}
	var got []line
	for _, l := range a.GetLines() {
		if l.GetKind() == hubv1.DiffLineKind_DIFF_LINE_KIND_DECORATION || l.GetKind() == hubv1.DiffLineKind_DIFF_LINE_KIND_FILE_ANCHOR {
			continue
		}
		got = append(got, line{l.GetKind(), l.GetOldLine(), l.GetNewLine(), strings.TrimLeft(lineText(l.GetCode()), "+- ")})
	}
	want := []line{
		{hubv1.DiffLineKind_DIFF_LINE_KIND_CONTEXT, 1, 1, "one"},
		{hubv1.DiffLineKind_DIFF_LINE_KIND_DELETE, 2, 0, "two"},
		{hubv1.DiffLineKind_DIFF_LINE_KIND_ADD, 0, 2, "two changed"},
		{hubv1.DiffLineKind_DIFF_LINE_KIND_CONTEXT, 3, 3, "three"},
		{hubv1.DiffLineKind_DIFF_LINE_KIND_ADD, 0, 4, "four"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("a.txt lines\n%v\nwant\n%v", got, want)
	}

	// No working tree: the diff of the pull request.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{
				Excluded: []string{"working"},
			},
		},
	})
	if got, want := fileNames(d), []string{"a.txt", "b.txt"}; !slices.Equal(got, want) {
		t.Errorf("no working tree: files %v, want %v", got, want)
	}
	if !d.GetGithub().GetFullView() {
		t.Errorf("no working tree: not the full view")
	}

	// The second commit and the working tree: a diff from the first
	// commit.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{
				Excluded: []string{e.commits[0]},
			},
		},
	})
	if got, want := fileNames(d), []string{"a.txt", "b.txt", "new.txt"}; !slices.Equal(got, want) || d.GetSelectionReset() != "" || d.GetBaseSha() != e.commits[0] {
		t.Errorf("no first commit: files %v, want %v (reset %q, base %s)", got, want, d.GetSelectionReset(), d.GetBaseSha())
	}

	// The first commit and the working tree: the working tree changes
	// b.txt, which only the second commit has, so the patches cannot be
	// combined, and the view shows all changes.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{
				Excluded: []string{e.commits[1]},
			},
		},
	})
	if d.GetSelectionReset() == "" {
		t.Errorf("a selection that cannot be combined was not reset; files %v", fileNames(d))
	} else if got, want := fileNames(d), []string{"a.txt", "b.txt", "new.txt"}; !slices.Equal(got, want) {
		t.Errorf("after the reset: files %v, want %v", got, want)
	}

	// The first commit only.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{
				Excluded: []string{e.commits[1], "working"},
			},
		},
	})
	if got, want := fileNames(d), []string{"a.txt"}; !slices.Equal(got, want) {
		t.Errorf("first commit: files %v, want %v", got, want)
	}

	// The second commit only: not contiguous with the end, so the patch
	// goes into a temporary index.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{
				Excluded: []string{e.commits[0], "working"},
			},
		},
	})
	if got, want := fileNames(d), []string{"b.txt"}; !slices.Equal(got, want) || d.GetSelectionReset() != "" {
		t.Errorf("second commit: files %v, want %v (reset %q)", got, want, d.GetSelectionReset())
	}

	// The commit view.
	d = e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_CommitSha{
			CommitSha: e.commits[1],
		},
	})
	if got, want := fileNames(d), []string{"b.txt"}; !slices.Equal(got, want) || d.GetCommitSha() != e.commits[1] {
		t.Errorf("commit view: files %v, want %v", got, want)
	}

	// A saved selection applies when the request has none.
	if _, err := e.hub.SaveSelection(context.Background(), connect.NewRequest(&hubv1.SaveSelectionRequest{
		Ref: featRef,
		Selection: &hubv1.Selection{
			Excluded: []string{"working"},
		},
	})); err != nil {
		t.Fatal(err)
	}
	d = e.diff(t, &hubv1.GetDiffRequest{})
	if got, want := fileNames(d), []string{"a.txt", "b.txt"}; !slices.Equal(got, want) {
		t.Errorf("saved selection: files %v, want %v", got, want)
	}
}

func TestSplitDiffDelta(t *testing.T) {
	if _, err := exec.LookPath("delta"); err != nil {
		t.Skip("no delta")
	}
	p := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(p, []byte("[core]\n\tpager = delta\n[delta]\n\tline-numbers = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	e := newSplitEnv(t, p)
	d := e.diff(t, &hubv1.GetDiffRequest{
		Columns: 100,
	})
	var a *hubv1.FileDiff
	for _, f := range d.GetFiles() {
		if f.GetPath() == "a.txt" {
			a = f
		}
	}
	if a == nil {
		t.Fatalf("no a.txt in %v", fileNames(d))
	}
	var adds, gutters int
	for _, l := range a.GetLines() {
		if l.GetKind() == hubv1.DiffLineKind_DIFF_LINE_KIND_ADD {
			adds++
			if strings.TrimSpace(lineText(l.GetCode())) == "four" && l.GetNewLine() != 4 {
				t.Errorf("four is line %d", l.GetNewLine())
			}
		}
		if len(l.GetGutter().GetRuns()) > 0 {
			gutters++
		}
	}
	if adds != 2 || gutters < 4 {
		t.Errorf("adds %d, gutters %d; lines:", adds, gutters)
		for _, l := range a.GetLines() {
			t.Logf("%v %d %d %q | %q", l.GetKind(), l.GetOldLine(), l.GetNewLine(), lineText(l.GetGutter()), lineText(l.GetCode()))
		}
	}
}

func TestSplitSessions(t *testing.T) {
	// A Rex server of the test only, with cat as the agent.
	startTestRex(t)
	oldCmd, oldName, oldHist := agentCmd, agentName, historyRoot
	t.Cleanup(func() {
		agentCmd, agentName, historyRoot = oldCmd, oldName, oldHist
	})
	agentCmd, agentName = "cat", "cat"
	historyRoot = t.TempDir()
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()

	start, err := e.hub.StartSession(ctx, connect.NewRequest(&hubv1.StartSessionRequest{
		Ref: featRef,
	}))
	if err != nil {
		t.Fatal(err)
	}
	pane := start.Msg.GetPaneId()
	if !start.Msg.GetStarted() || start.Msg.GetN() != 1 || start.Msg.GetAgent() != "cat" {
		t.Errorf("start %v", start.Msg)
	}
	sv, err := e.hub.GetSession(ctx, connect.NewRequest(&hubv1.GetSessionRequest{
		Target: &hubv1.GetSessionRequest_Checkout{
			Checkout: &hubv1.CheckoutSession{
				Ref: featRef,
			},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if v := sv.Msg.GetSession(); !v.GetRunning() || v.GetPaneId() != pane || v.GetHeading().GetBranch() != "tomhjp/feat" {
		t.Errorf("session %v", v)
	}

	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stream, err := e.hub.StreamTerminal(sctx, connect.NewRequest(&hubv1.StreamTerminalRequest{
		PaneId:      pane,
		WithHeading: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := e.hub.SendText(ctx, connect.NewRequest(&hubv1.SendTextRequest{
		PaneId: pane,
		Text:   "hello from the hub",
	})); err != nil {
		t.Fatal(err)
	}
	// The client keeps the rows as the stream tells.
	var rows []string
	var heading bool
	for stream.Receive() {
		m := stream.Msg()
		if m.GetHeading() != nil {
			heading = true
			continue
		}
		r := m.GetRows()
		if r.GetReset_() {
			rows = nil
		}
		rows = append(rows[int(r.GetDrop()):int(r.GetDrop()+r.GetKeep())], func() []string {
			var out []string
			for _, l := range r.GetAppend() {
				out = append(out, lineText(l))
			}
			return out
		}()...)
		n := 0
		for _, row := range rows {
			if strings.Contains(row, "hello from the hub") {
				n++
			}
		}
		// cat shows the line as it is typed, then writes it again.
		if n >= 2 {
			break
		}
	}
	if !heading {
		t.Errorf("no heading")
	}
	if !slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(r, "hello from the hub") }) {
		t.Fatalf("rows %q; err %v", rows, stream.Err())
	}

	stop, err := e.hub.StopSession(ctx, connect.NewRequest(&hubv1.StopSessionRequest{
		PaneId: pane,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if stop.Msg.GetHistoryId() == "" {
		t.Errorf("no history id")
	}
	if p := stop.Msg.GetTextPath(); p != "" {
		if b, err := os.ReadFile(p); err != nil || !strings.Contains(string(b), "hello from the hub") {
			t.Errorf("history text %q: %v", b, err)
		}
	} else {
		t.Errorf("no history text")
	}
}

func TestSplitReview(t *testing.T) {
	startTestRex(t)
	oldCmd, oldName, oldReview := agentCmd, agentName, reviewRoot
	t.Cleanup(func() {
		agentCmd, agentName, reviewRoot = oldCmd, oldName, oldReview
	})
	agentCmd, agentName = "cat", "cat"
	reviewRoot = t.TempDir()
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()

	// A draft from before the split, on the sandbox, and an agent
	// comment.
	ref, _ := resolveRepoRef("/worktrees/proj-feat/")
	head := selectionGit(t, e.wt, "rev-parse", "HEAD")
	if err := saveReview(ref, []reviewComment{
		{ID: "legacy1", File: "a.txt", NewLine: "2", Text: "old draft", Head: head, Created: time.Now()},
		{ID: "agent1", File: "b.txt", NewLine: "1", Text: "agent says", Author: "pi", Head: head, Created: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	list := func() []*hubv1.ReviewComment {
		t.Helper()
		resp, err := e.hub.ListComments(ctx, connect.NewRequest(&hubv1.ListCommentsRequest{
			Target: &hubv1.ListCommentsRequest_Ref{
				Ref: featRef,
			},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return resp.Msg.GetComments()
	}
	cs := list()
	if len(cs) != 2 {
		t.Fatalf("comments %v", cs)
	}
	sources := map[string]hubv1.CommentSource{}
	for _, c := range cs {
		sources[c.GetId()] = c.GetSource()
	}
	if sources["legacy1"] != hubv1.CommentSource_COMMENT_SOURCE_USER || sources["agent1"] != hubv1.CommentSource_COMMENT_SOURCE_AGENT {
		t.Errorf("sources %v", sources)
	}
	// The legacy draft left the sandbox.
	reviewMu.Lock()
	left, _ := loadReview(ref)
	reviewMu.Unlock()
	if len(left) != 1 || left[0].ID != "agent1" {
		t.Errorf("on the sandbox: %v", left)
	}

	// The drafts moved one time. A new comment with no author on the
	// sandbox (anything on the sandbox can write one) is not a draft of
	// the user: it stays on the sandbox, and shows as an agent comment.
	reviewMu.Lock()
	left, _ = loadReview(ref)
	left = append(left, reviewComment{ID: "planted", File: "a.txt", NewLine: "1", Text: "not from the user", Head: head, Created: time.Now()})
	err := saveReview(ref, left)
	reviewMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var planted *hubv1.ReviewComment
	for _, c := range list() {
		if c.GetId() == "planted" {
			planted = c
		}
	}
	if planted.GetSource() != hubv1.CommentSource_COMMENT_SOURCE_AGENT || planted.GetAuthor() != "unknown" {
		t.Errorf("a comment with no author after the move: %v", planted)
	}
	if _, err := e.hub.DeleteComments(ctx, connect.NewRequest(&hubv1.DeleteCommentsRequest{
		Target: &hubv1.DeleteCommentsRequest_Ref{
			Ref: featRef,
		},
		Ids: []string{"planted"},
	})); err != nil {
		t.Fatal(err)
	}

	// aix review finds the checkout by its directory.
	byPath, err := e.hub.ListComments(ctx, connect.NewRequest(&hubv1.ListCommentsRequest{
		Target: &hubv1.ListCommentsRequest_Path{
			Path: e.wt + "/sub/dir",
		},
	}))
	if err != nil || byPath.Msg.GetRef().GetName() != "proj-feat" || len(byPath.Msg.GetComments()) != 2 {
		t.Errorf("by path: %v, %v", byPath, err)
	}

	// A new draft, and an edit of the agent comment, which makes it a
	// draft.
	saved, err := e.hub.SaveComment(ctx, connect.NewRequest(&hubv1.SaveCommentRequest{
		Ref:     featRef,
		File:    "a.txt",
		NewLine: "4",
		Text:    "new draft",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.hub.SaveComment(ctx, connect.NewRequest(&hubv1.SaveCommentRequest{
		Ref:  featRef,
		Id:   "agent1",
		Text: "agent says, edited",
	})); err != nil {
		t.Fatal(err)
	}
	cs = list()
	if len(cs) != 3 || slices.ContainsFunc(cs, func(c *hubv1.ReviewComment) bool { return c.GetSource() == hubv1.CommentSource_COMMENT_SOURCE_AGENT }) {
		t.Errorf("after the edit: %v", cs)
	}

	// Send two of them to the session, which starts it.
	sent, err := e.hub.SendComments(ctx, connect.NewRequest(&hubv1.SendCommentsRequest{
		Ref: featRef,
		Ids: []string{"legacy1", saved.Msg.GetComment().GetId()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if sent.Msg.GetSent() != 2 || len(list()) != 1 {
		t.Errorf("sent %v; left %v", sent.Msg, list())
	}
	// cat writes the prompt back.
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, _ := capturePane(ctx, sent.Msg.GetPaneId())
		if strings.Contains(string(out), "a.txt:4 — new draft") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pane has no prompt:\n%s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestSplitFilesAndCommits(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()
	file := func(p string) *hubv1.FileView {
		t.Helper()
		resp, err := e.hub.GetFile(ctx, connect.NewRequest(&hubv1.GetFileRequest{
			Ref:  featRef,
			Path: p,
		}))
		if err != nil {
			t.Fatalf("GetFile %s: %v", p, err)
		}
		return resp.Msg.GetFile()
	}
	dir := file("")
	var names []string
	for _, en := range dir.GetDirectory().GetEntries() {
		names = append(names, en.GetName())
	}
	// Directories first; the ignored build dir is there, as today.
	if !slices.Equal(names[:1], []string{"build"}) || !slices.Contains(names, "new.txt") || !slices.Contains(names, ".gitignore") {
		t.Errorf("listing %v", names)
	}
	// A file of the snapshot, and an ignored file from the disk.
	if txt := file("new.txt").GetText(); len(txt.GetLines()) != 1 || lineText(txt.GetLines()[0]) != "new" {
		t.Errorf("new.txt %v", txt)
	}
	if txt := file("build/out").GetText(); len(txt.GetLines()) != 1 || lineText(txt.GetLines()[0]) != "ignored" {
		t.Errorf("build/out %v", txt)
	}
	if _, err := e.hub.GetFile(ctx, connect.NewRequest(&hubv1.GetFileRequest{
		Ref:  featRef,
		Path: "../proj/a.txt",
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a path with .. : %v", err)
	}

	// Reword the first commit, then commit the working tree that the
	// diff shows.
	d := e.diff(t, &hubv1.GetDiffRequest{})
	rw, err := e.hub.RewordCommit(ctx, connect.NewRequest(&hubv1.RewordCommitRequest{
		Ref:          featRef,
		Sha:          e.commits[0],
		Message:      "change two, reworded",
		ExpectedHead: d.GetHeadSha(),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(rw.Msg.GetRewritten()) != 2 {
		t.Errorf("rewritten %v", rw.Msg.GetRewritten())
	}
	// The old diff view is now out of date.
	if _, err := e.hub.CommitWorkingTree(ctx, connect.NewRequest(&hubv1.CommitWorkingTreeRequest{
		Ref:              featRef,
		Message:          "commit it",
		ExpectedSnapshot: d.GetSnapshotSha(),
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("commit with an old snapshot: %v", err)
	}
	d = e.diff(t, &hubv1.GetDiffRequest{})
	if _, err := e.hub.CommitWorkingTree(ctx, connect.NewRequest(&hubv1.CommitWorkingTreeRequest{
		Ref:              featRef,
		Message:          "commit it",
		ExpectedSnapshot: d.GetSnapshotSha(),
	})); err != nil {
		t.Fatal(err)
	}
	if st := selectionGit(t, e.wt, "status", "--porcelain"); st != "?? big.bin" {
		t.Errorf("status after the commit: %q", st)
	}
	if subj := selectionGit(t, e.wt, "log", "--format=%s", "-3"); subj != "commit it\nadd b\nchange two, reworded" {
		t.Errorf("log %q", subj)
	}
}

// A file that an agent changes after the check of the snapshot is not
// committed: the commit fails, and the checkout does not change.
func TestSplitCommitWorkingTreeChangedAfterSnapshot(t *testing.T) {
	newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()
	ref, ok := resolveRepoRef("/worktrees/proj-feat/")
	if !ok {
		t.Fatal("no worktree")
	}
	wt := ref.abs
	snap, err := snapshotCheckout(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	head := selectionGit(t, wt, "rev-parse", "HEAD")
	status := selectionGit(t, wt, "status", "--porcelain")
	// The agent writes a file after the snapshot.
	selectionWrite(t, wt, "late.txt", "late\n")
	if _, err := commitSnapshotTree(ctx, wt, snap, "commit it"); !errors.Is(err, errWorkingTreeChanged) {
		t.Fatalf("commit after a change: %v", err)
	}
	if got := selectionGit(t, wt, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved to %s", got)
	}
	got := selectionGit(t, wt, "status", "--porcelain")
	if !strings.Contains(got, "?? late.txt") || strings.Replace(got, "?? late.txt\n", "", 1) != status {
		t.Errorf("status %q, want %q and late.txt", got, status)
	}

	// With the file gone again, the tree is the snapshot, and the
	// commit has all of it.
	if err := os.Remove(filepath.Join(wt, "late.txt")); err != nil {
		t.Fatal(err)
	}
	sha, err := commitSnapshotTree(ctx, wt, snap, "commit it")
	if err != nil {
		t.Fatal(err)
	}
	if tree := selectionGit(t, wt, "rev-parse", sha+"^{tree}"); tree != snap.Tree {
		t.Errorf("tree %s, want %s", tree, snap.Tree)
	}
	if got := selectionGit(t, wt, "status", "--porcelain"); got != "?? big.bin" {
		t.Errorf("status after the commit %q", got)
	}
}

// An edit that keeps the line counts sends a checkout changed event, so
// that the diff views load again.
func TestSplitWatchSameCounts(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := e.sandbox.Watch(ctx, connect.NewRequest(&sandboxv1.WatchRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() || stream.Msg().GetHello() == nil {
		t.Fatalf("no hello: %v", stream.Err())
	}
	// "four" was an added line; "five" is one too.
	selectionWrite(t, e.wt, "a.txt", "one\ntwo changed\nthree\nfive\n")
	for stream.Receive() {
		if c := stream.Msg().GetCheckoutChanged(); c != nil && c.GetRef().GetName() == "proj-feat" {
			return
		}
	}
	t.Fatalf("no checkout changed event: %v", stream.Err())
}

func TestAgentSocket(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	sock := filepath.Join(t.TempDir(), "agent.sock")
	errCh := make(chan error, 1)
	startAgentSocket(sock, errCh)
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("socket %v: %v", fi, err)
	}
	c := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
	resp, err := c.Get("http://agent/api/review/diff?path=" + e.wt)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "=== a.txt") {
		t.Errorf("review diff: %d %s", resp.StatusCode, b)
	}
	// The URLs in the replies are on the web UI of -web-url. A worktree
	// that the agent API creates, it can also remove.
	oldWebURL := webURL
	webURL = "https://wdd.example.ts.net"
	t.Cleanup(func() { webURL = oldWebURL })
	post := func(path, body string) (int, map[string]string) {
		t.Helper()
		resp, err := c.Post("http://agent"+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]string
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	// A repo with no remote: the create fetches no main branch.
	local := filepath.Join(rootDir, "local")
	selectionGit(t, rootDir, "init", "-q", "-b", "main", local)
	selectionGit(t, local, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	code, out := post("/api/worktrees/create", `{"repo":"local","branch":"tomhjp/agent"}`)
	if code != 200 || out["url"] != "https://wdd.example.ts.net/worktrees/local-tomhjp-agent/" {
		t.Fatalf("worktree create: %d %v", code, out)
	}
	if code, _ := post("/api/worktrees/remove", `{"name":"local-tomhjp-agent"}`); code != http.StatusNoContent {
		t.Fatalf("worktree remove: %d", code)
	}
	if _, err := os.Stat(out["path"]); !os.IsNotExist(err) {
		t.Errorf("the worktree %s is still there: %v", out["path"], err)
	}
	// The agent API has no session or pane routes.
	resp, err = c.Post("http://agent/api/pane/input", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("pane input: %d", resp.StatusCode)
	}
}

// TestSplitWorktrees checks the worktree RPCs of the sandbox service,
// and the Connect codes of their errors.
func TestSplitWorktrees(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()
	// A repo with no remote: the create fetches no main branch.
	local := filepath.Join(rootDir, "local")
	selectionGit(t, rootDir, "init", "-q", "-b", "main", local)
	selectionGit(t, local, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	if err := statsManager.RefreshDiscovery(ctx); err != nil {
		t.Fatal(err)
	}
	create := func() *sandboxv1.CreateWorktreeResponse {
		t.Helper()
		resp, err := e.sandbox.CreateWorktree(ctx, connect.NewRequest(&sandboxv1.CreateWorktreeRequest{
			From:   protoRef("repos", "local"),
			Branch: "one",
		}))
		if err != nil {
			t.Fatal(err)
		}
		return resp.Msg
	}
	first := create()
	want := filepath.Join(worktreesRoot, "local", "one")
	if !first.GetCreated() || first.GetPath() != want || first.GetRef().GetName() != "local-one" {
		t.Fatalf("create: %v", first)
	}
	if again := create(); again.GetCreated() || again.GetPath() != want {
		t.Fatalf("create again: %v", again)
	}

	_, err := e.sandbox.RenameWorktree(ctx, connect.NewRequest(&sandboxv1.RenameWorktreeRequest{
		Ref:    first.GetRef(),
		Branch: "bad name",
	}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("rename to a bad name: %v", err)
	}
	renamed, err := e.sandbox.RenameWorktree(ctx, connect.NewRequest(&sandboxv1.RenameWorktreeRequest{
		Ref:    first.GetRef(),
		Branch: "two",
	}))
	if err != nil || renamed.Msg.GetRef().GetName() != "local-two" || renamed.Msg.GetOldBranch() != "one" {
		t.Fatalf("rename: %v, %v", renamed, err)
	}

	remove := func() error {
		_, err := e.sandbox.RemoveWorktree(ctx, connect.NewRequest(&sandboxv1.RemoveWorktreeRequest{
			Ref: renamed.Msg.GetRef(),
		}))
		return err
	}
	if err := remove(); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(renamed.Msg.GetPath()); !os.IsNotExist(err) {
		t.Errorf("the worktree is still there: %v", err)
	}
	if err := remove(); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("remove again: %v", err)
	}
}
