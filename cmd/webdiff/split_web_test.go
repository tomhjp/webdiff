package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// The tests of the web UI of wdd (internal/wdd/web), with the sandbox
// service and wdd of splitEnv.

// get returns the status, the headers, and the body of a GET of the web
// UI. header has extra request headers.
func (e *splitEnv) get(t *testing.T, path string, header ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.web+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	// Ask for no gzip, so that the body is plain.
	req.Header.Set("Accept-Encoding", "identity")
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

// waitTarget waits until the stats of the worktree name have ok. The
// stats change after a file system event.
func (e *splitEnv) waitTarget(t *testing.T, name string, ok func(repostats.Target) bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if target, found := statsManager.Lookup(repostats.Worktree, name); found && ok(target) {
			return
		}
		if time.Now().After(deadline) {
			target, found := statsManager.Lookup(repostats.Worktree, name)
			t.Fatalf("the stats of %s do not change: %v %+v", name, found, target)
		}
		if err := statsManager.RefreshDiscovery(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := statsManager.Current(context.Background()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func wantContains(t *testing.T, what, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s does not contain %q", what, w)
		}
	}
}

func TestSplitWebPages(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))

	status, h, body := e.get(t, "/")
	if status != http.StatusOK {
		t.Fatalf("home: %d %s", status, body)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src") && !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("home: CSP %q", csp)
	}
	wantContains(t, "home", body,
		`href="/worktrees/proj-feat/"`,
		`<span class="branch-title-name">tomhjp/feat</span>`,
		`2 commits`,
		`src="/app.js"`,
	)

	status, _, body = e.get(t, "/worktrees/proj-feat/")
	if status != http.StatusOK {
		t.Fatalf("diff: %d %s", status, body)
	}
	wantContains(t, "diff", body,
		`<details id="file-a-txt" data-file="a.txt" open>`,
		`data-file="new.txt"`,
		`class="line line-add" data-file="a.txt" data-new-line="2"`,
		`id="send-comments" data-session-n="1" data-kind="worktrees" data-name="proj-feat" data-head="`+e.commits[1]+`"`,
		`<pre class="commit-message">change two`+"\n\n"+`The body of the message.</pre>`,
		`data-commit="working"`,
		`id="wt-remove-btn" data-name="proj-feat"`,
	)

	// ?file= has only the lines of one file.
	status, _, body = e.get(t, "/worktrees/proj-feat/?file=b.txt")
	if status != http.StatusOK || !strings.Contains(body, `data-file="b.txt"`) || strings.Contains(body, `data-file="a.txt"`) || strings.Contains(body, "<html") {
		t.Errorf("file fragment: %d %s", status, body)
	}
	if status, _, _ := e.get(t, "/worktrees/proj-feat/?file=missing.txt"); status != http.StatusNotFound {
		t.Errorf("fragment of a file that does not change: %d", status)
	}

	// The commit view.
	status, _, body = e.get(t, "/worktrees/proj-feat/?commit="+e.commits[0])
	if status != http.StatusOK {
		t.Fatalf("commit view: %d", status)
	}
	wantContains(t, "commit view", body, `data-commit="1"`, `class="diff-picker-current"`)
	if strings.Contains(body, `data-file="b.txt"`) {
		t.Error("the commit view of the first commit has b.txt")
	}

	// The file view and the raw view.
	status, _, body = e.get(t, "/file/worktrees/proj-feat/a.txt")
	if status != http.StatusOK {
		t.Fatalf("file: %d %s", status, body)
	}
	wantContains(t, "file", body, `id="L2"`, `two changed`, `data-copy="`)
	status, h, body = e.get(t, "/file/worktrees/proj-feat/a.txt?raw=1")
	if status != http.StatusOK || body != "one\ntwo changed\nthree\nfour\n" {
		t.Errorf("raw: %d %q", status, body)
	}
	if ct := h.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("raw: content type %q", ct)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox") {
		t.Errorf("raw: CSP %q", csp)
	}
	status, _, body = e.get(t, "/file/worktrees/proj-feat/")
	if status != http.StatusOK {
		t.Fatalf("directory: %d", status)
	}
	wantContains(t, "directory", body, `href="/file/worktrees/proj-feat/a.txt"`, `href="/file/worktrees/proj-feat/build"`)
	if strings.Contains(body, `>.git<`) {
		t.Error("the directory listing has .git")
	}

	if status, _, _ := e.get(t, "/history/"); status != http.StatusOK {
		t.Errorf("history: %d", status)
	}
	if status, _, _ := e.get(t, "/worktrees/no-such/"); status != http.StatusNotFound {
		t.Errorf("a missing checkout: %d", status)
	}
}

// A page of another site cannot make the browser call the hub service
// or start an agent.
func TestSplitWebCrossSite(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	status, _, _ := e.get(t, "/agent/worktrees/proj-feat/", "Sec-Fetch-Site", "cross-site")
	if status != http.StatusForbidden {
		t.Errorf("cross-site /agent/: %d, want 403", status)
	}
	for _, tc := range []struct {
		site, ctype string
		want        int
	}{
		{"cross-site", "application/json", http.StatusForbidden},
		{"same-site", "application/json", http.StatusForbidden},
		{"", "text/plain", http.StatusUnsupportedMediaType},
		{"", "application/x-www-form-urlencoded", http.StatusBadRequest},
		{"same-origin", "application/json", http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodPost, e.web+"/webdiff.hub.v1alpha1.HubService/GetHome", strings.NewReader("{}"))
		req.Header.Set("Content-Type", tc.ctype)
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("GetHome with Sec-Fetch-Site %q and %s: %d, want %d", tc.site, tc.ctype, resp.StatusCode, tc.want)
		}
	}
}

// Text from the sandbox is only text on the pages: a file name, a
// commit message, and a branch name with markup.
func TestSplitWebHostileText(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	evil := `x"><img src=x onerror=alert(1)>.txt`
	selectionWrite(t, e.wt, evil, "<script>alert(2)</script>\n")
	selectionGit(t, e.wt, "add", evil)
	selectionGit(t, e.wt, "commit", "-qm", "evil <script>alert(3)</script>\n\nUpdates #7")
	e.waitTarget(t, "proj-feat", func(t repostats.Target) bool { return t.Commits == 3 })
	pages := []string{
		"/",
		"/worktrees/proj-feat/",
		"/file/worktrees/proj-feat/",
		"/file/worktrees/proj-feat/" + url.PathEscape(evil),
	}
	for _, p := range pages {
		status, _, body := e.get(t, p)
		if status != http.StatusOK {
			t.Errorf("%s: %d %s", p, status, body)
			continue
		}
		for _, bad := range []string{"<img src=x", "<script>alert", `"><img`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s has the raw markup %q", p, bad)
			}
		}
	}
	// The commit names an issue, which shows on the line of the branch.
	_, _, body := e.get(t, "/")
	wantContains(t, "home", body, `href="https://github.com/tomhjp/proj/issues/7"`, `>#7</a>`)
}

// A renamed file shows as a rename, and a generated file shows with no
// lines until the page loads them.
func TestSplitWebRenameAndGenerated(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	// Commit the working tree, then rename a file and add generated
	// files.
	selectionGit(t, e.wt, "add", "-A")
	selectionGit(t, e.wt, "commit", "-qm", "work")
	selectionGit(t, e.wt, "mv", "b.txt", "bee.txt")
	selectionWrite(t, e.wt, "gen.go", "// Code generated by test; DO NOT EDIT.\n\npackage gen\n")
	if err := os.MkdirAll(filepath.Join(e.wt, "out"), 0700); err != nil {
		t.Fatal(err)
	}
	selectionWrite(t, e.wt, "out/data.txt", "data\n")
	selectionWrite(t, e.wt, ".gitattributes", "/out/** linguist-generated=true\n")
	selectionGit(t, e.wt, "add", "-A")
	selectionGit(t, e.wt, "commit", "-qm", "rename and generate")

	d := e.diff(t, &hubv1.GetDiffRequest{
		View: &hubv1.GetDiffRequest_Selection{
			Selection: &hubv1.Selection{},
		},
	})
	byPath := map[string]*hubv1.FileDiff{}
	for _, f := range d.GetFiles() {
		byPath[f.GetPath()] = f
	}
	if f := byPath["bee.txt"]; f == nil || f.GetOldPath() != "" && f.GetOldPath() != "b.txt" {
		t.Errorf("bee.txt: %v", f)
	}
	if _, ok := byPath["b.txt"]; ok {
		t.Error("the rename shows the old path as a file")
	}
	for _, p := range []string{"gen.go", "out/data.txt"} {
		f := byPath[p]
		if f == nil || !f.GetGenerated() || len(f.GetLines()) != 0 || f.GetAdded() == 0 {
			t.Errorf("%s: %v, want generated with no lines", p, f)
		}
	}
	if f := byPath[".gitattributes"]; f == nil || f.GetGenerated() {
		t.Errorf(".gitattributes: %v", f)
	}

	_, _, body := e.get(t, "/worktrees/proj-feat/")
	wantContains(t, "diff", body,
		`data-file="gen.go" data-generated="1"`,
		`class="toggle generated-load"`,
		`<span class="stats-files">generated</span>`,
	)
	_, _, body = e.get(t, "/worktrees/proj-feat/?file=gen.go")
	wantContains(t, "generated fragment", body, `data-file="gen.go"`, `DO NOT EDIT`)

	resp, err := e.hub.GetDiff(context.Background(), connect.NewRequest(&hubv1.GetDiffRequest{
		Ref:  featRef,
		File: "gen.go",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if fs := resp.Msg.GetDiff().GetFiles(); len(fs) != 1 || fs[0].GetGenerated() || len(fs[0].GetLines()) == 0 {
		t.Errorf("GetDiff with file: %v", fs)
	}
}

// The issues that the user writes for a branch are on wdd, and follow a
// rename of the worktree.
func TestSplitBranchIssues(t *testing.T) {
	e := newSplitEnv(t, plainGitConfig(t))
	ctx := context.Background()
	if _, err := e.hub.SetBranchIssues(ctx, connect.NewRequest(&hubv1.SetBranchIssuesRequest{
		Branch: "tomhjp/feat",
		Repo:   "tomhjp/proj",
		Issues: "#3, corp#4",
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.hub.SetBranchIssues(ctx, connect.NewRequest(&hubv1.SetBranchIssuesRequest{
		Branch: "tomhjp/feat",
		Issues: "not-an-issue",
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a bad list: %v", err)
	}
	groupIssues := func() []string {
		t.Helper()
		home, err := e.hub.GetHome(ctx, connect.NewRequest(&hubv1.GetHomeRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range home.Msg.GetHome().GetWorktreeGroups() {
			for _, i := range g.GetIssues().GetManual() {
				out = append(out, g.GetIssues().GetBranch()+" "+i.GetLabel())
			}
		}
		return out
	}
	if got := strings.Join(groupIssues(), ","); got != "tomhjp/feat #3,tomhjp/feat corp#4" {
		t.Errorf("issues %q", got)
	}
	renamed, err := e.hub.RenameWorktree(ctx, connect.NewRequest(&hubv1.RenameWorktreeRequest{
		Ref:    featRef,
		Branch: "tomhjp/other",
	}))
	if err != nil {
		t.Fatal(err)
	}
	e.waitTarget(t, renamed.Msg.GetRef().GetName(), func(t repostats.Target) bool { return t.Branch == "tomhjp/other" })
	if got := strings.Join(groupIssues(), ","); got != "tomhjp/other #3,tomhjp/other corp#4" {
		t.Errorf("issues after the rename %q", got)
	}
}
