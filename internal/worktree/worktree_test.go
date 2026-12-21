package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitIn runs git in path, and returns its output.
func gitIn(t *testing.T, path string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %s: %v: %s", path, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLeaf(t *testing.T) {
	cases := []struct{ branch, want string }{
		{"tomhjp/fix-x", "fix-x"},
		{"tomhjp/Fix-X", "fix-x"},
		{"gabriel/queue-metrics", "gabriel-queue-metrics"},
		{"main", "main"},
		{"tomhjp/a/b", "a-b"},
		{"tomhjp/", ""},
		{"", ""},
		{"!!!", ""},
		{"tomhjp/.hidden", "hidden"},
		{"feat/v1.2_x", "feat-v1.2_x"},
	}
	for _, tc := range cases {
		if got := Leaf(tc.branch, "tomhjp/"); got != tc.want {
			t.Errorf("Leaf(%q) = %q, want %q", tc.branch, got, tc.want)
		}
	}
}

func TestSessionName(t *testing.T) {
	if got := SessionName("corp-v1.2 x:y"); got != "corp-v1-2-x-y-wd" {
		t.Errorf("SessionName = %q", got)
	}
	for n, want := range map[int]string{0: "corp-wd", 1: "corp-wd", 2: "corp-wd2", 13: "corp-wd13"} {
		if got := NumberedSessionName("corp", n); got != want {
			t.Errorf("NumberedSessionName(corp, %d) = %q, want %q", n, got, want)
		}
	}
}

// testRepos makes a remote with the branches main and tomhjp/remote, and
// <root>/repo, a clone of it. Then the remote gets a new commit on main.
// It returns the root, the commit of main in the clone, and the new
// commit of main in the remote.
func testRepos(t *testing.T) (root, oldMain, newMain string) {
	t.Helper()
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed")
	remote := filepath.Join(dir, "remote.git")
	root = filepath.Join(dir, "root")
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(seed, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, seed, "init", "-q", "-b", "main")
	gitIn(t, seed, "config", "user.name", "Test")
	gitIn(t, seed, "config", "user.email", "test@example.com")
	gitIn(t, seed, "commit", "-qm", "first", "--allow-empty")
	gitIn(t, seed, "branch", "tomhjp/remote")
	oldMain = gitIn(t, seed, "rev-parse", "HEAD")
	gitIn(t, dir, "clone", "-q", "--bare", seed, remote)
	gitIn(t, dir, "clone", "-q", remote, repo)
	gitIn(t, seed, "remote", "add", "origin", remote)
	gitIn(t, seed, "commit", "-qm", "second", "--allow-empty")
	gitIn(t, seed, "push", "-q", "origin", "main")
	newMain = gitIn(t, seed, "rev-parse", "HEAD")
	return root, oldMain, newMain
}

func TestAdd(t *testing.T) {
	root, oldMain, newMain := testRepos(t)
	repo := filepath.Join(root, "repo")
	gitIn(t, repo, "branch", "tomhjp/local", oldMain)

	for _, tc := range []struct {
		branch string
		want   string // the commit of the new worktree
	}{
		// A new branch starts from the latest main of the remote.
		{"tomhjp/new", newMain},
		// A local branch is checked out.
		{"tomhjp/local", oldMain},
		// A branch of the remote is checked out.
		{"tomhjp/remote", oldMain},
	} {
		path := filepath.Join(root, Dir, "repo", Leaf(tc.branch, "tomhjp/"))
		err := Add(AddOptions{
			Src:      repo,
			Path:     path,
			Branch:   tc.branch,
			FromMain: true,
		})
		if err != nil {
			t.Fatalf("Add %s: %v", tc.branch, err)
		}
		if got := gitIn(t, path, "rev-parse", "HEAD"); got != tc.want {
			t.Errorf("%s: HEAD = %s, want %s", tc.branch, got, tc.want)
		}
		if got := gitIn(t, path, "symbolic-ref", "--short", "HEAD"); got != tc.branch {
			t.Errorf("%s: branch = %s", tc.branch, got)
		}
		// The main repo of the worktree (and of a directory in it) is
		// the repo.
		sub := filepath.Join(path, "sub")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := MainRepo(sub); err != nil || got != repo {
			t.Errorf("MainRepo(%s) = %q, %v; want %q", sub, got, err, repo)
		}
	}
	if got, err := MainRepo(repo); err != nil || got != repo {
		t.Errorf("MainRepo(%s) = %q, %v; want %q", repo, got, err, repo)
	}
	if _, err := MainRepo(t.TempDir()); err == nil {
		t.Error("MainRepo of a directory outside git: no error")
	}
}

func TestFetchPR(t *testing.T) {
	root, oldMain, newMain := testRepos(t)
	repo := filepath.Join(root, "repo")
	remote := gitIn(t, repo, "remote", "get-url", "origin")
	// A pull request from a fork: only refs/pull/7/head has it.
	gitIn(t, remote, "update-ref", "refs/pull/7/head", newMain)

	// A branch that the remote does not have is not an error.
	got, err := Fetch(repo, FetchOptions{
		Branch: "tomhjp/none",
		PR:     7,
	})
	if err != nil || got != "origin" {
		t.Fatalf("Fetch = %q, %v", got, err)
	}
	if sha := gitIn(t, repo, "rev-parse", PullRef(7)); sha != newMain {
		t.Errorf("%s = %s, want %s", PullRef(7), sha, newMain)
	}
	if sha := gitIn(t, repo, "rev-parse", "origin/main"); sha != newMain {
		t.Errorf("origin/main = %s, want %s", sha, newMain)
	}
	// The branch of the remote comes with it.
	if _, err := Fetch(repo, FetchOptions{Branch: "tomhjp/remote"}); err != nil {
		t.Fatal(err)
	}
	if sha := gitIn(t, repo, "rev-parse", "origin/tomhjp/remote"); sha != oldMain {
		t.Errorf("origin/tomhjp/remote = %s, want %s", sha, oldMain)
	}

	path := filepath.Join(root, Dir, "repo", "review-pr-7")
	err = Add(AddOptions{
		Src:     repo,
		Path:    path,
		Branch:  "review/pr-7",
		PR:      7,
		Fetched: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sha := gitIn(t, path, "rev-parse", "HEAD"); sha != newMain {
		t.Errorf("HEAD = %s, want %s", sha, newMain)
	}
}

func TestAddPRWithNoRemote(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	err := Add(AddOptions{
		Src:    repo,
		Path:   filepath.Join(t.TempDir(), "wt"),
		Branch: "review/pr-1",
		PR:     1,
	})
	if err != ErrNoRemote {
		t.Errorf("err = %v, want ErrNoRemote", err)
	}
}

func TestFetchRemoteMainWithExistingBranch(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed")
	remote := filepath.Join(dir, "remote.git")
	repo := filepath.Join(dir, "repo")
	git := func(path string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %s: %v: %s", path, strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.Mkdir(seed, 0700); err != nil {
		t.Fatal(err)
	}
	git(seed, "init", "-q", "-b", "main")
	git(seed, "config", "user.name", "Test")
	git(seed, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(seed, "file"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(seed, "add", "file")
	git(seed, "commit", "-qm", "first")
	first := git(seed, "rev-parse", "HEAD")
	cmd := exec.Command("git", "clone", "-q", "--bare", seed, remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone bare: %v: %s", err, out)
	}
	cmd = exec.Command("git", "clone", "-q", remote, repo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	git(repo, "config", "user.name", "Test")
	git(repo, "config", "user.email", "test@example.com")
	git(repo, "checkout", "-qb", "feature")
	git(repo, "commit", "-qm", "feature", "--allow-empty")
	feature := git(repo, "rev-parse", "HEAD")

	git(seed, "remote", "add", "origin", remote)
	git(seed, "commit", "-qm", "upstream", "--allow-empty")
	git(seed, "push", "-q", "origin", "main")
	upstream := git(seed, "rev-parse", "HEAD")
	if err := FetchRemoteMain(repo, "origin"); err != nil {
		t.Fatal(err)
	}
	if got := git(repo, "rev-parse", "origin/main"); got != upstream {
		t.Errorf("origin/main = %s, want %s", got, upstream)
	}
	if got := git(repo, "rev-parse", "main"); got != first {
		t.Errorf("local main changed: %s", got)
	}
	if got := git(repo, "rev-parse", "feature"); got != feature {
		t.Errorf("feature changed: %s", got)
	}

	git(seed, "reset", "--hard", first)
	git(seed, "commit", "-qm", "rewrite", "--allow-empty")
	git(seed, "push", "-q", "--force", "origin", "main")
	if err := FetchRemoteMain(repo, "origin"); err == nil {
		t.Fatal("fetch accepted a non-fast-forward update")
	}
	if got := git(repo, "rev-parse", "origin/main"); got != upstream {
		t.Errorf("origin/main changed after rejected fetch: %s", got)
	}
}
