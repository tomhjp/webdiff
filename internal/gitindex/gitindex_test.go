package gitindex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestAcquireTracksWorkingTreeWithoutChangingRealIndex(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "config", "user.email", "test@example.com")
	git(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "tracked.txt")
	git(t, repo, "commit", "-qm", "initial")
	realIndexBefore, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cache := New(filepath.Join(t.TempDir(), "indexes"))
	env, release, err := cache.Acquire(context.Background(), repo, "repos-repo")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "diff", "--cached", "--name-only", "HEAD")
	cmd.Dir = repo
	cmd.Env = env
	out, err := cmd.Output()
	release()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "new.txt\ntracked.txt\n"; got != want {
		t.Fatalf("changed files = %q, want %q", got, want)
	}
	realIndexAfter, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if string(realIndexBefore) != string(realIndexAfter) {
		t.Fatal("Acquire changed the checkout's real index")
	}
	if got := git(t, repo, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("real index has staged changes: %q", got)
	}
}

// TestAcquireSeedsFromRealIndex checks that a private index that starts
// from a copy of the real index shows the working tree, also when the
// real index has staged content that is not in the working tree.
func TestAcquireSeedsFromRealIndex(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "config", "user.email", "test@example.com")
	git(t, repo, "config", "user.name", "Test")
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\n")
	write("b.txt", "one\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "initial")

	// Stage a version of a.txt that the working tree does not have, with
	// the stat data of the file (git apply --cached gives no stat data,
	// but update-index does).
	write("a.txt", "staged\n")
	git(t, repo, "add", "a.txt")
	write("a.txt", "working\n")
	// Stage b.txt, then delete it from the working tree.
	write("b.txt", "two\n")
	git(t, repo, "add", "b.txt")
	if err := os.Remove(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatal(err)
	}
	write("c.txt", "new\n")

	cache := New(filepath.Join(t.TempDir(), "indexes"))
	env, release, err := cache.Acquire(context.Background(), repo, "k")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "diff", "--cached", "--name-status", "HEAD")
	cmd.Dir = repo
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("git", "show", ":a.txt")
	cmd.Dir = repo
	cmd.Env = env
	a, err := cmd.Output()
	release()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "M\ta.txt\nD\tb.txt\nA\tc.txt\n"; got != want {
		t.Errorf("changes = %q, want %q", got, want)
	}
	if string(a) != "working\n" {
		t.Errorf("a.txt = %q, want the working tree", a)
	}
}
