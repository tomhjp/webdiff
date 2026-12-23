package wkdiff

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestFuzzy(t *testing.T) {
	texts := []string{
		"internal/wkdiff/view.go",
		"internal/wkdiff/tuiview.go",
		"internal/wkdiff/picker.go",
		"docs/wk/README.md",
	}
	rs := make([][]rune, len(texts))
	for i, s := range texts {
		rs[i] = []rune(s)
	}
	for _, tt := range []struct {
		query string
		want  []string // the best first
	}{
		{"", texts},
		{"view", []string{"internal/wkdiff/view.go", "internal/wkdiff/tuiview.go"}},
		{"pkr", []string{"internal/wkdiff/picker.go"}},
		{"wk readme", []string{"docs/wk/README.md"}},
		{"README", []string{"docs/wk/README.md"}},
		{"Readme", nil}, // upper case: match the case
		{"zzz", nil},
	} {
		idx, ms := fuzzyFilter(tt.query, rs)
		var got []string
		for _, i := range idx {
			got = append(got, texts[i])
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("%q: got %q, want %q", tt.query, got, tt.want)
		}
		for k, m := range ms {
			if tt.query != "" && len(m.pos) < len(strings.ReplaceAll(tt.query, " ", "")) {
				t.Errorf("%q: %s: %d positions", tt.query, got[k], len(m.pos))
			}
		}
	}
}

func TestIsTestFile(t *testing.T) {
	for p, want := range map[string]bool{
		"wkdiff/view_test.go":       true,
		"web/app.test.ts":           true,
		"web/app.spec.js":           true,
		"py/test_api.py":            true,
		"pkg/testdata/a.txt":        true,
		"web/__tests__/x.js":        true,
		"wkdiff/view.go":            false,
		"wkdiff/testing.go":         false,
		"docs/contest.md":           false,
		"cmd/testserver/main.go":    false,
		"wkdiff/fixtures/latest.go": false,
	} {
		if got := isTestFile(p); got != want {
			t.Errorf("isTestFile(%q) = %v, want %v", p, got, want)
		}
	}
}

const pickerDiff = `diff --git a/a.go b/a.go
index 1111111..2222222 100644
--- a/a.go
+++ b/a.go
@@ -1,3 +1,3 @@
 package a
-func Old() {}
+func Shiny() {}
 // end
diff --git a/a_test.go b/a_test.go
index 1111111..2222222 100644
--- a/a_test.go
+++ b/a_test.go
@@ -1,2 +1,3 @@
 package a
+func TestShiny(t *testing.T) {}
 // end
diff --git a/b.go b/b.go
index 1111111..2222222 100644
--- a/b.go
+++ b/b.go
@@ -1,2 +1,3 @@
 package a
+var unique = 42
 // end
`

func newTestTUIView(t *testing.T) *tuiView {
	t.Helper()
	v := &viewer{
		diff: &Diff{
			Files: parseFiles(splitLines(pickerDiff), nil),
		},
		layout: string(LayoutDesktop),
	}
	tv := &tuiView{
		v: v,
		t: &tui{
			w:   80,
			h:   12,
			out: io.Discard,
		},
		view: viewDiff,
	}
	tv.layout()
	return tv
}

func (tv *tuiView) keys(s string) {
	for _, r := range s {
		k := string(r)
		if r == '\r' {
			k = "enter"
		}
		tv.handle(context.Background(), input{
			kind: inKey,
			key:  k,
		})
	}
}

func TestTUITestFilesFolded(t *testing.T) {
	tv := newTestTUIView(t)
	if !tv.v.folded["a_test.go"] || tv.v.folded["a.go"] || tv.v.folded["b.go"] {
		t.Fatalf("folded = %v, want only a_test.go", tv.v.folded)
	}
	// An open test file stays open when the diff renders again.
	delete(tv.v.folded, "a_test.go")
	tv.layout()
	if tv.v.folded["a_test.go"] {
		t.Errorf("a_test.go folded again")
	}
}

func TestTUIPickFile(t *testing.T) {
	tv := newTestTUIView(t)
	tv.keys("gb.go")
	if tv.picker == nil || len(tv.picker.hits) != 1 {
		t.Fatalf("picker = %+v", tv.picker)
	}
	tv.keys("\r")
	if tv.picker != nil {
		t.Fatal("picker still open")
	}
	if want := tv.idx.Files[2].Row; tv.offset != min(want, len(tv.rows)-tv.bodyH()) {
		t.Errorf("offset %d, want the row of b.go %d", tv.offset, want)
	}
	// A folded file opens.
	tv.keys("ga_test\r")
	if tv.v.folded["a_test.go"] {
		t.Errorf("a_test.go still folded")
	}
	// esc closes with no change.
	off := tv.offset
	tv.keys("ga.go")
	tv.handle(context.Background(), input{
		kind: inKey,
		key:  "esc",
	})
	if tv.picker != nil || tv.offset != off {
		t.Errorf("esc: picker %v, offset %d, want %d", tv.picker, tv.offset, off)
	}
}

func TestTUIPickLine(t *testing.T) {
	tv := newTestTUIView(t)
	tv.keys("ftestshiny\r")
	// The line is in a_test.go, which was folded.
	if tv.v.folded["a_test.go"] {
		t.Fatalf("a_test.go still folded")
	}
	found := false
	for y := range tv.bodyH() {
		m := tv.idx.Meta[min(tv.offset+y, len(tv.idx.Meta)-1)]
		if m.Kind == 'l' && m.File == 1 && m.Line == 2 {
			found = true
		}
	}
	if !found {
		t.Errorf("line 2 of a_test.go is not on the screen (offset %d)", tv.offset)
	}
}

func TestTUIPickFold(t *testing.T) {
	tv := newTestTUIView(t)
	// All files that match fold, if one is open.
	tv.keys("t.go\r")
	for _, p := range []string{"a.go", "a_test.go", "b.go"} {
		if !tv.v.folded[p] {
			t.Errorf("%s not folded", p)
		}
	}
	// They are all folded: they all open.
	tv.keys("t.go\r")
	if len(tv.v.folded) != 0 {
		t.Errorf("folded = %v, want none", tv.v.folded)
	}
	// Only the matches change.
	tv.keys("ttest\r")
	if !tv.v.folded["a_test.go"] || tv.v.folded["a.go"] || tv.v.folded["b.go"] {
		t.Errorf("folded = %v, want only a_test.go", tv.v.folded)
	}
}

func TestPickerRows(t *testing.T) {
	for _, w := range []int{20, 40, 80} {
		tv := newTestTUIView(t)
		tv.t.w = w
		for _, k := range []string{"g", "f", "t"} {
			tv.keys(k + "a")
			rows := tv.picker.rows(w, tv.bodyH())
			if len(rows) != tv.bodyH() {
				t.Errorf("w=%d %s: %d rows, want %d", w, k, len(rows), tv.bodyH())
			}
			for i, r := range rows {
				if got := runewidth.StringWidth(escRE.ReplaceAllString(r, "")); got > w {
					t.Errorf("w=%d %s: row %d is %d wide: %q", w, k, i, got, r)
				}
			}
			tv.picker = nil
		}
	}
	tv := newTestTUIView(t)
	tv.keys("fzzz")
	if got := escRE.ReplaceAllString(tv.picker.rows(80, tv.bodyH())[1], ""); !strings.Contains(got, "No matches") {
		t.Errorf("row 1 = %q", got)
	}
}

// The picker alone, as the scrollback view uses it: keys, taps, and the
// fold toggle.
func TestPicker(t *testing.T) {
	files := parseFiles(splitLines(pickerDiff), nil)
	folded := map[string]bool{
		"a_test.go": true,
	}
	type in = input
	key := func(k string) in {
		return in{
			kind: inKey,
			key:  k,
		}
	}
	p := newPicker(pickFile, files, folded)
	p.rows(80, 10)
	for _, ev := range []in{key("a"), key("down"), key("enter")} {
		p.input(ev)
	}
	if it, ok := p.choice(); !ok || files[it.file].Path != "a_test.go" {
		t.Errorf("choice %+v %v, want a_test.go", it, ok)
	}
	// A tap on the second match (row 2: the query is row 0).
	p = newPicker(pickFile, files, folded)
	p.rows(80, 10)
	p.input(in{
		kind: inTap,
		y:    2,
	})
	if it, ok := p.choice(); !ok || files[it.file].Path != "a_test.go" {
		t.Errorf("tap: choice %+v %v, want a_test.go", it, ok)
	}
	// esc closes with no choice.
	p = newPicker(pickFile, files, folded)
	p.input(key("esc"))
	if _, ok := p.choice(); !p.done || ok {
		t.Errorf("esc: done %v, choice %v", p.done, ok)
	}
	// Fold: the matches are all folded, so they open.
	p = newPicker(pickFold, files, folded)
	for _, k := range []string{"t", "e", "s", "t", "enter"} {
		p.input(key(k))
	}
	if opened := p.toggleFolds(folded); len(opened) != 1 || folded["a_test.go"] {
		t.Errorf("opened %v, folded %v", opened, folded)
	}
}

func TestViewerFoldTests(t *testing.T) {
	v := &viewer{
		diff: &Diff{
			Files: parseFiles(splitLines(pickerDiff), nil),
		},
	}
	v.foldTests()
	if !v.folded["a_test.go"] || v.folded["a.go"] {
		t.Fatalf("folded = %v", v.folded)
	}
	_, idx := Render(v.diff, Meta{}, 80, LayoutDesktop, RenderOptions{
		Folded: v.folded,
	})
	if idx.lineRow(1, "new", 2) >= 0 {
		t.Errorf("a line of a folded file has a row")
	}
	if row := idx.lineRow(2, "new", 2); row < 0 || idx.Meta[row].File != 2 {
		t.Errorf("lineRow of b.go line 2 = %d", row)
	}
}
