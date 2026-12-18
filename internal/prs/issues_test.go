package prs

import (
	"slices"
	"testing"
)

func TestIssueLabel(t *testing.T) {
	for _, tc := range []struct {
		ref  Issue
		base string
		want string
	}{
		{Issue{"tailscale/corp", 1}, "tailscale/corp", "#1"},
		{Issue{"tailscale/corp", 1}, "tailscale/tb", "corp#1"},
		{Issue{"tailscale/tailscale", 2}, "tailscale/corp", "oss#2"},
		{Issue{"tailscale/tailscale", 2}, "tailscale/tailscale", "#2"},
		{Issue{"tailscale/tb", 3}, "tailscale/corp", "tailscale/tb#3"},
		// A line about more than one repo names the repo of each issue.
		{Issue{"tailscale/tb", 3}, "", "tailscale/tb#3"},
		{Issue{"tailscale/corp", 4}, "", "corp#4"},
	} {
		if got := tc.ref.Label(tc.base); got != tc.want {
			t.Errorf("%v.Label(%q) = %q, want %q", tc.ref, tc.base, got, tc.want)
		}
	}
}

func TestParseIssueList(t *testing.T) {
	got, err := ParseIssueList(" #1, 2 corp#3;oss#4 tailscale/tb#5 https://github.com/o/r/issues/6 https://github.com/o/r/pull/7/ #1 ", "tailscale/gotst")
	if err != nil {
		t.Fatal(err)
	}
	want := []Issue{
		{"tailscale/gotst", 1},
		{"tailscale/gotst", 2},
		{"tailscale/corp", 3},
		{"tailscale/tailscale", 4},
		{"tailscale/tb", 5},
		{"o/r", 6},
		{"o/r", 7},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	if got, err := ParseIssueList("  ", "o/r"); err != nil || len(got) != 0 {
		t.Errorf("empty list: got %v, %v", got, err)
	}
	for _, bad := range []string{"#x", "foo#1", "a/b/c#1", "#0", "-3", "https://github.com/o/r/commit/1"} {
		if _, err := ParseIssueList(bad, "o/r"); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	// A relative reference needs a repo.
	if _, err := ParseIssueList("#1", ""); err == nil {
		t.Error("#1 with no repo: no error")
	}
	if got, err := ParseIssueList("corp#1", ""); err != nil || !slices.Equal(got, []Issue{{"tailscale/corp", 1}}) {
		t.Errorf("corp#1 with no repo: got %v, %v", got, err)
	}
}

func TestCommitIssueRefs(t *testing.T) {
	msg := `cmd/foo: fix the thing (see #99 in the text)

Step #2 of the plan does not name an issue.

Updates #1
Fixes: tailscale/corp#2, #3.
updates tailscale/tailscale#4 and #5
Updates #cleanup
Fixes https://github.com/o/r/issues/6
Updates 7

Signed-off-by: A <a@example.com>`
	got := CommitIssues(msg)
	want := []Issue{
		{"", 1},
		{"tailscale/corp", 2},
		{"", 3},
		{"tailscale/tailscale", 4},
		{"", 5},
		{"o/r", 6},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestIssueLine(t *testing.T) {
	for line, want := range map[string]bool{
		"Updates #1":                   true,
		"  fixes: tailscale/corp#2":    true,
		"Signed-off-by: A <a@b.c>":     false,
		"Step #2 of the plan":          false,
		"see https://github.com/o/r/1": true,
		"":                             false,
	} {
		if got := IssueLine(line); got != want {
			t.Errorf("IssueLine(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestStore(t *testing.T) {
	path := t.TempDir() + "/sub/branch-issues.json"
	s := LoadStore(path)
	if got := s.Get("b"); len(got) != 0 {
		t.Fatalf("new store: got %v", got)
	}
	want := []Issue{{"o/r", 1}, {"tailscale/corp", 2}}
	if err := s.Set("b", want); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename("b", "c"); err != nil {
		t.Fatal(err)
	}
	s = LoadStore(path)
	if got := s.Get("c"); !slices.Equal(got, want) {
		t.Errorf("after reload: got %v, want %v", got, want)
	}
	if got := s.Get("b"); len(got) != 0 {
		t.Errorf("old branch: got %v", got)
	}
}
