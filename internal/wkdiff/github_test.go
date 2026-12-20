package wkdiff

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseGHRef(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want ghRef
		ok   bool
	}{
		{"123", ghRef{Number: 123}, true},
		{"#123", ghRef{Number: 123}, true},
		{"tailscale/corp#45", ghRef{Repo: "tailscale/corp", Number: 45}, true},
		{"https://github.com/tailscale/corp/issues/45", ghRef{Repo: "tailscale/corp", Number: 45}, true},
		{"https://github.com/tailscale/corp/pull/45/files", ghRef{Repo: "tailscale/corp", Number: 45}, true},
		{"https://github.com/tailscale/corp/pull/45#issuecomment-1", ghRef{Repo: "tailscale/corp", Number: 45}, true},
		{"http://www.github.com/a/b.c/issues/7?x=1", ghRef{Repo: "a/b.c", Number: 7}, true},
		{"0", ghRef{}, false},
		{"fix-thing", ghRef{}, false},
		{"tomhjp/fix", ghRef{}, false},
		{"https://github.com/tailscale/corp", ghRef{}, false},
		{"https://example.com/a/b/issues/1", ghRef{}, false},
	} {
		got, ok := parseGHRef(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseGHRef(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRemoteRepo(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/tailscale/corp.git":           "tailscale/corp",
		"https://github.com/tailscale/corp":               "tailscale/corp",
		"git@github.com:tailscale/corp.git":               "tailscale/corp",
		"ssh://git@github.com/tailscale/corp.git":         "tailscale/corp",
		"git://rogitproxy.corp.ts.net/tailscale/corp.git": "tailscale/corp",
		"https://github.com/a/b.c.git/":                   "a/b.c",
	} {
		m := remoteRepoRE.FindStringSubmatch(in)
		if m == nil || m[1]+"/"+m[2] != want {
			t.Errorf("%s: %v, want %s", in, m, want)
		}
	}
}

func TestTopicFrom(t *testing.T) {
	for in, want := range map[string]string{
		"tempvm-arm64-shutdown-timeout":                "tempvm-arm64-shutdown-timeout",
		"`Fix: Arm64 shutdown`\n":                      "fix-arm64-shutdown",
		"cmd/ciguestlet: expose CPU topology":          "cmd-ciguestlet-expose-cpu-topology",
		"a very long name that goes on and on and on!": "a-very-long-name-that-goes-on-and-on-and",
		"--":             "",
		"Ünïcode only ✓": "n-code-only",
	} {
		if got := topicFrom(in); got != want {
			t.Errorf("topicFrom(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContext(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	git("remote", "add", "origin", "https://github.com/tailscale/corp.git")
	git("checkout", "-q", "-b", "tomhjp/fix.v2")

	if got, err := Context(repo); err != nil || got != "" {
		t.Fatalf("Context with no config = %q, %v", got, err)
	}
	ref := ghRef{
		Repo:   "tailscale/corp",
		Number: 123,
	}
	if err := setBranchConfig(repo, "tomhjp/fix.v2", cfgIssue, ref.String()); err != nil {
		t.Fatal(err)
	}
	if err := setBranchConfig(repo, "tomhjp/fix.v2", cfgTitle, `Fix "it"`); err != nil {
		t.Fatal(err)
	}
	got, err := Context(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"tomhjp/fix.v2",
		"tailscale/corp#123",
		`"Fix \"it\""`,
		"https://github.com/tailscale/corp/issues/123",
		`"Updates #123"`,
		"gh issue view 123 -R tailscale/corp",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Context does not have %q:\n%s", want, got)
		}
	}
	if b := branchForIssue(repo, ref); b != "tomhjp/fix.v2" {
		t.Errorf("branchForIssue = %q", b)
	}
	if b := branchForIssue(repo, ghRef{Repo: "tailscale/corp", Number: 12}); b != "" {
		t.Errorf("branchForIssue of another issue = %q", b)
	}

	// An issue of another repo has its full name.
	text := contextText("b", "tailscale/corp", "tailscale/tailscale#9", "tailscale/corp#10", "")
	if !strings.Contains(text, `"Updates tailscale/tailscale#9"`) || !strings.Contains(text, "Its pull request is tailscale/corp#10.") {
		t.Errorf("contextText:\n%s", text)
	}
	text = contextText("b", "tailscale/corp", "", "tailscale/corp#10", "T")
	if !strings.Contains(text, "pull request tailscale/corp#10") || !strings.Contains(text, "gh pr view 10 -R tailscale/corp") {
		t.Errorf("contextText of a pull request:\n%s", text)
	}
}

func TestRepoFinder(t *testing.T) {
	root := t.TempDir()
	mk := func(name, url string) string {
		t.Helper()
		p := filepath.Join(root, name)
		for _, args := range [][]string{
			{"init", "-q", "-b", "main", p},
			{"-C", p, "remote", "add", "origin", url},
		} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		return p
	}
	corp := mk("corp", "git://rogitproxy.corp.ts.net/tailscale/corp.git")
	oss := mk("tailscale", "https://github.com/tailscale/tailscale.git")
	other := mk("other", "git@github.com:someone/other.git")
	fallback := []string{"tailscale/corp", "tailscale/tailscale", "tailscale/missing"}

	// Not in a repo: the fallback repos that are in the code directory.
	f := newRepoFinder(t.TempDir(), root)
	ghs, repos := f.candidates(fallback)
	if !slices.Equal(ghs, []string{"tailscale/corp", "tailscale/tailscale"}) || !slices.Equal(repos, []string{corp, oss}) {
		t.Errorf("candidates outside a repo = %v, %v", ghs, repos)
	}
	// In a repo: that repo first.
	f = newRepoFinder(other, "")
	ghs, repos = f.candidates(fallback)
	if !slices.Equal(ghs, []string{"someone/other", "tailscale/corp", "tailscale/tailscale"}) || !slices.Equal(repos, []string{other, corp, oss}) {
		t.Errorf("candidates in a repo = %v, %v", ghs, repos)
	}
	// In a fallback repo: no repo twice.
	f = newRepoFinder(oss, "")
	ghs, _ = f.candidates(fallback)
	if !slices.Equal(ghs, []string{"tailscale/tailscale", "tailscale/corp"}) {
		t.Errorf("candidates in tailscale = %v", ghs)
	}
	if got := f.find("TailScale/Corp"); got != corp {
		t.Errorf("find = %q, want %q", got, corp)
	}
}
