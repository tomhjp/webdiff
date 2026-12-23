package wkdiff

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestParseStyled(t *testing.T) {
	in := "\x1b[34m 12 \x1b[0m│\x1b[48;2;0;40;0m+\x1b[38;5;28mfoo\x1b]52;c;eA==\x07\x1b[0m\x1b[48;2;0;40;0m\x1b[0K\x1b[0m"
	sl := parseStyled(in)
	if got, want := sl.Text(), " 12 │+foo"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if !sl.HasFill || sl.Fill != rgb(0, 40, 0) {
		t.Errorf("fill = %v %v, want rgb(0,40,0)", sl.HasFill, sl.Fill)
	}
	if st := sl.Runs[len(sl.Runs)-1].Style; st.FG != indexed(28) || st.BG != rgb(0, 40, 0) {
		t.Errorf("last run style = %+v", st)
	}
	if strings.ContainsRune(sl.Text(), 0x1b) {
		t.Error("escape left in text")
	}
}

func TestSplitStyled(t *testing.T) {
	tests := []struct {
		name, colored string
		prefix        byte
		text          string
		wantGutter    string
		wantCode      string
		ok            bool
	}{
		{"delta gutter", "\x1b[34m  1 ⋮  2 │\x1b[0m+\tfoo │ bar", '+', "\tfoo │ bar", "  1 ⋮  2 │", "\tfoo │ bar", true},
		{"delta tabs", "  1 ⋮  2 │ " + "    x", ' ', "\tx", "  1 ⋮  2 │", "    x", true},
		{"git only", "\x1b[31m-gone\x1b[m", '-', "gone", "", "gone", true},
		{"empty context", " \x1b[m", ' ', "", "", "", true},
		{"mismatch", "+something else", '+', "foo", "", "", false},
		{"hidden in text", "+a\x1b[31mb", '+', "a\x1b[31mb", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, c, ok := splitStyled(parseStyled(tt.colored), tt.prefix, tt.text)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			if got := (StyledLine{Runs: g}).Text(); got != tt.wantGutter {
				t.Errorf("gutter = %q, want %q", got, tt.wantGutter)
			}
			if got := (StyledLine{Runs: c}).Text(); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if c == nil {
				t.Error("code is nil")
			}
		})
	}
}

func TestGitHeaderPaths(t *testing.T) {
	for in, want := range map[string][2]string{
		"a/x.go b/x.go":             {"x.go", "x.go"},
		"a/with space b/with space": {"with space", "with space"},
		"a/old b/new":               {"old", "new"},
	} {
		o, n := gitHeaderPaths(in)
		if o != want[0] || n != want[1] {
			t.Errorf("gitHeaderPaths(%q) = %q, %q; want %q", in, o, n, want)
		}
	}
}

const sampleDiff = `diff --git a/render.go b/render.go
index 1111111..2222222 100644
--- a/render.go
+++ b/render.go
@@ -10,4 +10,5 @@ func main() {
 	ctx := context.Background()
-	old := "日本語 text that is quite long and must wrap somewhere on a narrow phone screen"
+	new := "日本語 text that is quite long and must wrap somewhere on a narrow phone screen"
+	evil := "` + "\x1b]52;c;ZXZpbA==\x07\u202e" + `"
 	return
@@ -40,2 +41,2 @@
-x
+y
diff --git a/old name.txt b/new name.txt
similarity index 100%
rename from old name.txt
rename to new name.txt
diff --git a/bin.dat b/bin.dat
index 1111111..2222222 100644
Binary files a/bin.dat and b/bin.dat differ
`

var escRE = regexp.MustCompile(`\x1b\[[0-9;]*[mK]|\x1b\]133;A\x07|\x1b\]8;;[^\x1b]*\x1b\\`)

func TestParseFiles(t *testing.T) {
	files := parseFiles(splitLines(sampleDiff), nil)
	if len(files) != 3 {
		t.Fatalf("%d files, want 3", len(files))
	}
	f := files[0]
	if f.Path != "render.go" || f.Added != 3 || f.Removed != 2 || len(f.Hunks) != 2 {
		t.Errorf("file 0 = %+v", f)
	}
	if l := f.Hunks[0].Lines[2]; l.Kind != '+' || l.New != 11 || l.Old != 0 {
		t.Errorf("line = %+v", l)
	}
	if f := files[1]; f.Status != 'R' || f.OldPath != "old name.txt" || f.Path != "new name.txt" {
		t.Errorf("rename = %+v", f)
	}
	if f := files[2]; !f.Binary || f.Path != "bin.dat" {
		t.Errorf("binary = %+v", f)
	}
}

func TestRenderWidthAndSafety(t *testing.T) {
	files := parseFiles(splitLines(sampleDiff), nil)
	d := &Diff{Files: files}
	for _, w := range []int{20, 33, 46, 80, 120} {
		for _, layout := range []Layout{LayoutDesktop, LayoutMobile} {
			rows, idx := Render(d, Meta{Repo: "repo", Scope: ScopeUncommitted, Label: "HEAD…working tree"}, w, layout, RenderOptions{Comments: map[string][]Comment{lineKey("render.go", "new", 11): {{Path: "render.go", Side: "new", Line: 11, Text: "a comment that is long enough to wrap on a narrow screen, with \x1b[31m in it"}}}})
			if idx.Rows != len(rows) {
				t.Errorf("index rows %d, want %d", idx.Rows, len(rows))
			}
			for i, r := range rows {
				plain := escRE.ReplaceAllString(r, "")
				if strings.ContainsFunc(plain, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0x202e }) {
					t.Errorf("w=%d %s row %d has a control character: %q", w, layout, i, r)
				}
				if got := runewidth.StringWidth(plain); got > w {
					t.Errorf("w=%d %s row %d is %d wide: %q", w, layout, i, got, plain)
				}
			}
			for _, f := range idx.Files {
				if !strings.Contains(rows[f.Row], promptMark) {
					t.Errorf("w=%d %s: file %s row %d has no mark", w, layout, f.Path, f.Row)
				}
			}
			all := escRE.ReplaceAllString(strings.Join(rows, "\n"), "")
			if w >= 46 && (!strings.Contains(all, "<U+001B>]52") || !strings.Contains(all, "<U+202E>")) {
				t.Errorf("w=%d %s: hidden characters not marked", w, layout)
			}
		}
	}
}

// TestRenderFileNames checks that the title row of each file heading
// and each hunk heading show the name of the file.
func TestRenderFileNames(t *testing.T) {
	files := parseFiles(splitLines(sampleDiff), nil)
	d := &Diff{Files: files}
	for _, layout := range []Layout{LayoutDesktop, LayoutMobile} {
		rows, idx := Render(d, Meta{}, 46, layout, RenderOptions{})
		for i, f := range idx.Files {
			name := path.Base(files[i].Path)
			if f.TitleRow <= f.Row {
				t.Errorf("%s: %s title row %d, heading row %d", layout, name, f.TitleRow, f.Row)
			}
			if got := escRE.ReplaceAllString(rows[f.TitleRow], ""); !strings.Contains(got, name) {
				t.Errorf("%s: title row %q has no %q", layout, got, name)
			}
			for j, h := range files[i].Hunks {
				row := f.TitleRow
				for !strings.HasPrefix(escRE.ReplaceAllString(rows[row], ""), "@@") {
					row++
				}
				if j > 0 {
					row = f.Hunks[j-1]
				}
				got := strings.TrimRight(escRE.ReplaceAllString(rows[row], ""), " ")
				if !strings.HasSuffix(got, name) {
					t.Errorf("%s: hunk %s of %s: %q", layout, h.Range, name, got)
				}
			}
		}
	}
}

func TestWrapCells(t *testing.T) {
	cs := cellsOf([]Run{{Text: "aaaa bbbb cccc"}}, 0)
	var got []string
	for _, row := range wrapCells(cs, 10, 6) {
		var b strings.Builder
		for _, c := range row {
			b.WriteString(c.text)
		}
		got = append(got, b.String())
	}
	want := []string{"aaaa bbbb ", "cccc"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wrap = %q, want %q", got, want)
	}
	// A wide character never splits.
	cs = cellsOf([]Run{{Text: "日本語"}}, 0)
	for _, row := range wrapCells(cs, 3, 3) {
		if cellsWidth(row) > 3 {
			t.Errorf("row too wide: %d", cellsWidth(row))
		}
	}
}

func TestParseInput(t *testing.T) {
	in := []byte("a\x1b[<0;5;2M\x1b[<0;5;2m\x1b[<65;1;1M\x1b[200~x\ny\x1b[201~\r\x7f\x1b[A日\x1b[H\x1b[4~\x0e\x10")
	evs, rest := parseInput(in)
	if len(rest) != 0 {
		t.Fatalf("rest %q", rest)
	}
	var got []string
	for _, e := range evs {
		switch e.kind {
		case inKey:
			got = append(got, "key:"+e.key)
		case inTap:
			got = append(got, fmt.Sprintf("tap:%d,%d", e.x, e.y))
		case inWheel:
			got = append(got, fmt.Sprintf("wheel:%d", e.dy))
		case inPaste:
			got = append(got, "paste:"+e.text)
		}
	}
	want := "key:a tap:4,1 wheel:1 paste:x\ny key:enter key:backspace key:up key:日 key:home key:end key:ctrl+n key:ctrl+p"
	if strings.Join(got, " ") != want {
		t.Errorf("got  %q\nwant %q", strings.Join(got, " "), want)
	}
	// An incomplete sequence waits for more bytes.
	if evs, rest := parseInput([]byte("\x1b[<0;5")); len(evs) != 0 || len(rest) == 0 {
		t.Errorf("incomplete: %v %q", evs, rest)
	}
}

// TestNavCommit checks that the navigator sees a commit: the
// fingerprint changes, the uncommitted changes go, and the commit has
// its message.
func TestNavCommit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ctx := t.Context()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a"), []byte("a\n"), 0o644)
	git("add", "a")
	git("commit", "-q", "-m", "first")
	git("checkout", "-q", "-b", "topic")
	os.WriteFile(filepath.Join(dir, "a"), []byte("b\n"), 0o644)

	repo, err := OpenRepo(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	nv := newNavView(NavConfig{
		Base: "main",
	}, repo)
	nv.t = &tui{
		w: 60,
		h: 40,
	}
	nv.load(ctx)
	if nv.uncommitted.Files != 1 || len(nv.commits) != 0 {
		t.Fatalf("before the commit: uncommitted %+v, %d commits", nv.uncommitted, len(nv.commits))
	}
	if fp := nv.currentFingerprint(ctx); fp != nv.fingerprint {
		t.Fatalf("fingerprint %q, want %q", fp, nv.fingerprint)
	}

	git("commit", "-q", "-am", "change a\n\nThe body,\nin two lines.")
	if fp := nv.currentFingerprint(ctx); fp == nv.fingerprint {
		t.Fatalf("the fingerprint did not change after a commit: %q", fp)
	}
	nv.load(ctx)
	if nv.uncommitted.Files != 0 {
		t.Errorf("after the commit: uncommitted %+v", nv.uncommitted)
	}
	if len(nv.commits) != 1 {
		t.Fatalf("after the commit: %d commits", len(nv.commits))
	}
	c := nv.commits[0]
	if c.Subject != "change a" || c.Stat.Files != 1 {
		t.Errorf("commit = %+v", c)
	}

	// The list has the commit, and under it its files: the message,
	// then a. A tap on the commit hides them.
	os.WriteFile(filepath.Join(dir, "b"), []byte("new\n"), 0o644)
	nv.load(ctx)
	files := func() []string {
		var out []string
		for _, r := range nv.listRows() {
			if r.action == "open" {
				out = append(out, r.change.key+":"+r.file.Path)
			}
		}
		return out
	}
	want := []string{
		uncommittedKey + ":b",
		c.SHA + ":" + CommitMessagePath,
		c.SHA + ":a",
	}
	if got := files(); !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
	for _, r := range nv.listRows() {
		if r.action == "toggle" && r.change.key == c.SHA {
			nv.toggle(ctx, r.change)
			break
		}
	}
	if got := files(); !slices.Equal(got, want[:1]) {
		t.Errorf("files after the toggle = %q, want %q", got, want[:1])
	}

	// The diff of the commit has the commit message as its first file.
	rg, err := repo.Resolve(ctx, ScopeCommit, c.SHA)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Compute(ctx, repo, rg, Options{
		NoFilter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Files[0].Path != CommitMessagePath || d.Files[1].Path != "a" {
		t.Fatalf("files = %v", d.Files)
	}
	if d.Added != 1 || d.Removed != 1 {
		t.Errorf("size = +%d -%d, want the size without the message", d.Added, d.Removed)
	}
	var got []string
	for _, l := range d.Files[0].Hunks[0].Lines {
		got = append(got, l.Text)
	}
	text := strings.Join(got, "\n")
	if text != "change a\n\nThe body,\nin two lines." {
		t.Errorf("message file:\n%s", text)
	}
	// Without the message for a path filter.
	d, err = Compute(ctx, repo, rg, Options{
		NoFilter: true,
		Paths:    []string{"a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 {
		t.Errorf("with a path filter: %d files", len(d.Files))
	}
}

func TestFindApp(t *testing.T) {
	client := func(id, label, kind, display, node string) clientInfo {
		var cl clientInfo
		cl.ID, cl.State = id, "connected"
		cl.Info.Kind, cl.Info.Platform, cl.Info.Label = "app", "ios", label
		cl.Principal.Kind, cl.Principal.Display, cl.Principal.Node = kind, display, node
		return cl
	}
	tsPhone := client("c1", "iPhone", "tailscale", "me@example.com", "phone")
	paired := client("c2", "iPhone", "paired_device", "iPhone", "")
	otherPaired := client("c3", "iPhone", "paired_device", "Other iPhone", "")
	ipad := client("c4", "iPad", "paired_device", "iPad", "")

	app := &appRef{
		label:    "iPhone",
		platform: "ios",
		who:      principalID(tsPhone),
		known:    true,
	}
	for _, tt := range []struct {
		name    string
		clients []clientInfo
		want    string
	}{
		{"same principal", []clientInfo{ipad, paired, tsPhone}, "c1"},
		{"tailscale then rex pair", []clientInfo{ipad, paired}, "c2"},
		{"two others with the label", []clientInfo{paired, otherPaired}, ""},
		{"no app with the label", []clientInfo{ipad}, ""},
	} {
		cl, ok := findApp(app, tt.clients)
		if got := map[bool]string{true: cl.ID}[ok]; got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
	// A paired device is the same app when it connects again.
	app.who = principalID(paired)
	if cl, ok := findApp(app, []clientInfo{otherPaired, paired}); !ok || cl.ID != "c2" {
		t.Errorf("paired device again: got %q, %v", cl.ID, ok)
	}
}

// The navigator gives the client ID of the app now in each request, so
// that a pane that got an old ID can scroll.
func TestLoadRequestClient(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("REX_BLOCK", "block:test")
	p := RequestPath("block:test")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	v := &viewer{
		cfg: Config{
			Client: "client:old",
		},
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"scope":"commit","commit":"abc","focus":"a.go","client":"client:new"}`)
	if ok, _ := v.loadRequest(); !ok {
		t.Fatal("no request")
	}
	if v.cfg.Client != "client:new" {
		t.Errorf("Client = %q, want client:new", v.cfg.Client)
	}
	// A request with no client keeps the client.
	write(`{"scope":"commit","commit":"abc","focus":"b.go"}`)
	if ok, _ := v.loadRequest(); !ok {
		t.Fatal("no request")
	}
	if v.cfg.Client != "client:new" {
		t.Errorf("Client = %q, want client:new", v.cfg.Client)
	}
}

// A restart of the navigator keeps the file pane and the open changes.
func TestNavRestore(t *testing.T) {
	newNav := func() *navView {
		return &navView{
			expanded: map[string]bool{},
			seen:     map[string]bool{},
		}
	}
	nv := newNav()
	nv.pane, nv.paneMode, nv.paneKey, nv.paneFile = "block:p", "comment", "abc", "a.go"
	nv.offset = 4
	nv.expanded["abc"], nv.expanded["def"] = true, false
	f := nv.restartFlags(context.Background())
	if f["background"] != "true" {
		t.Errorf("background = %q, want true", f["background"])
	}
	nv2 := newNav()
	nv2.restore(f["restore"])
	if nv2.pane != "block:p" || nv2.paneMode != "comment" || nv2.paneKey != "abc" || nv2.paneFile != "a.go" || nv2.offset != 4 {
		t.Errorf("restored pane %q %q %q %q, offset %d", nv2.pane, nv2.paneMode, nv2.paneKey, nv2.paneFile, nv2.offset)
	}
	if !nv2.expanded["abc"] || nv2.expanded["def"] || !nv2.seen["def"] {
		t.Errorf("restored expanded %v, seen %v", nv2.expanded, nv2.seen)
	}
}
