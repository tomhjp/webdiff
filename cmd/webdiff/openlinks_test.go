package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteOpenButtons(t *testing.T) {
	t.Run("copies aix commands", func(t *testing.T) {
		var b strings.Builder
		writeOpenButtons(&b, "/home/ubuntu/ai/webdiff", "dir-open")
		got := b.String()
		for _, want := range []string{
			`data-copy="aix open zed /home/ubuntu/ai/webdiff"`,
			`data-copy="aix open code /home/ubuntu/ai/webdiff"`,
			`data-copy="aix ssh /home/ubuntu/ai/webdiff"`,
			`class="dir-open open-link" type="button"`,
			`<use href="#icon-zed"/>`,
			`<use href="#icon-vscode"/>`,
			`<use href="#icon-ghostty"/>`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("output missing %s:\n%s", want, got)
			}
		}
		// The page starts no program on the laptop.
		if strings.Contains(got, "href=") && strings.Contains(got, "://") {
			t.Errorf("output has a deep link:\n%s", got)
		}
	})

	// A <use> naming a symbol the sprite doesn't define renders as an empty
	// box, which looks like a missing button rather than an error.
	t.Run("sprite defines every referenced symbol", func(t *testing.T) {
		var b strings.Builder
		writeOpenButtons(&b, "/tmp/x", "dir-open")
		for _, id := range []string{"icon-zed", "icon-vscode", "icon-ghostty"} {
			if !strings.Contains(b.String(), `href="#`+id+`"`) {
				t.Fatalf("no button references %s", id)
			}
			if !strings.Contains(iconSprite, `<symbol id="`+id+`"`) {
				t.Errorf("sprite has no <symbol id=%q>", id)
			}
		}
	})

	// aix accepts only plain paths, so a command for another path would
	// not work. Such paths get no buttons. This also keeps shell
	// metacharacters out of the commands.
	for _, dir := range []string{"", "relative", `/tmp/a"><script>&x=1`, "/tmp/a b", "/tmp/a;rm", "/tmp/../etc"} {
		t.Run("suppressed for "+dir, func(t *testing.T) {
			var b strings.Builder
			writeOpenButtons(&b, dir, "dir-open")
			if b.Len() != 0 {
				t.Errorf("want no output, got %q", b.String())
			}
		})
	}
}

func TestFirstChangedLine(t *testing.T) {
	for _, tc := range []struct {
		name  string
		canon []diffLine
		want  int
	}{
		{"empty", nil, 1},
		{"add after context", []diffLine{
			{kind: ' ', oldLine: 4, newLine: 4},
			{kind: '+', newLine: 5},
		}, 5},
		{"delete after context", []diffLine{
			{kind: ' ', oldLine: 4, newLine: 6},
			{kind: '-', oldLine: 5},
		}, 7},
		{"delete at start", []diffLine{
			{kind: '-', oldLine: 1},
			{kind: ' ', oldLine: 2, newLine: 1},
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstChangedLine(tc.canon); got != tc.want {
				t.Errorf("firstChangedLine = %d, want %d", got, tc.want)
			}
		})
	}
}

// The editor links in the diff page heading open the checkout. The
// heading of each file has links that open that file at its first change.
func TestDiffPageEditorLinks(t *testing.T) {
	repo, wt := renameTestWorktree(t)
	lines := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	for _, name := range []string{"small.go", "big.go", "gone.txt"} {
		selectionWrite(t, repo, name, lines)
	}
	selectionGit(t, repo, "add", ".")
	selectionGit(t, repo, "commit", "-qm", "files")
	selectionGit(t, wt, "reset", "-q", "--hard", "main")
	selectionWrite(t, wt, "small.go", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n10\n")
	selectionWrite(t, wt, "big.go", "1\n2\nthree\nfour\nfive\n6\n7\n8\n9\n10\n")
	if err := os.Remove(filepath.Join(wt, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	ref, ok := resolveRepoRef("/worktrees/repo-source/")
	if !ok {
		t.Fatal("cannot resolve worktree")
	}
	w := httptest.NewRecorder()
	renderRepo(w, httptest.NewRequest(http.MethodGet, ref.url, nil), ref)
	if w.Code != http.StatusOK {
		t.Fatalf("render: %d", w.Code)
	}
	html := w.Body.String()

	toolbar, files, ok := strings.Cut(html, `<nav class="pillbar">`)
	if !ok {
		t.Fatal("missing pillbar")
	}
	for _, want := range []string{
		`class="toggle open-link" type="button" data-copy="aix open zed ` + wt + `"`,
		`class="toggle open-link" type="button" data-copy="aix open code ` + wt + `"`,
		`data-copy="aix ssh ` + wt + `"`,
	} {
		if !strings.Contains(toolbar, want) {
			t.Errorf("page heading is missing %s", want)
		}
	}

	for _, want := range []string{
		`data-copy="aix open zed ` + wt + `/big.go:3"`,
		`data-copy="aix open code ` + wt + `/big.go:3"`,
		`data-copy="aix open zed ` + wt + `/small.go:5"`,
		`data-copy="aix open code ` + wt + `/small.go:5"`,
	} {
		if !strings.Contains(files, want) {
			t.Errorf("file headings are missing %s", want)
		}
	}
	if !strings.Contains(files, `data-file="gone.txt"`) {
		t.Fatal("deleted file is not in the diff")
	}
	if strings.Contains(files, "gone.txt:") {
		t.Error("deleted file has editor links")
	}
}
