package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// commitEditMu makes sure that only one commit edit changes a repo at a
// time. Edits come from a person, so one lock for all repos is
// sufficient.
var commitEditMu sync.Mutex

// cleanCommitMessage removes the blank lines at the start and end of
// msg and the spaces at the ends of its lines, and adds a final
// newline. A message with no text is an error.
func cleanCommitMessage(msg string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t\r")
	}
	out := strings.Trim(strings.Join(lines, "\n"), "\n")
	if out == "" {
		return "", errors.New("the commit message is empty")
	}
	return out + "\n", nil
}

// gitRun runs git in repo with stdin as its input and env added to the
// environment. It returns the output without the final newline. The
// error has the standard error output of git.
func gitRun(ctx context.Context, repo, stdin string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// rewordCommit gives commit sha of the branch of repo the message msg.
// It then makes the commits after sha again on top of the new commit,
// with the same trees and messages, and moves the branch (or a
// detached HEAD) to the new last commit. Only commit objects change,
// so the index and the working tree stay the same, and there can be no
// conflicts.
//
// sha must be one of the commits that branchCommits returns. The
// returned map has the new SHA of each commit that changes.
func rewordCommit(ctx context.Context, repo, sha, msg string) (map[string]string, error) {
	git := func(stdin string, env []string, args ...string) (string, error) {
		return gitRun(ctx, repo, stdin, env, args...)
	}
	head, err := git("", nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	commits, err := branchCommits(ctx, repo)
	if err != nil {
		return nil, err
	}
	i := -1
	for j, c := range commits {
		if c.SHA == sha {
			i = j
			break
		}
	}
	if i < 0 {
		return nil, fmt.Errorf("commit %q is not on this branch; reload the page", sha)
	}
	chain := commits[i:]
	if chain[len(chain)-1].SHA != head {
		return nil, errors.New("HEAD changed; reload the page")
	}

	// A branch that was merged after sha can contain sha. Only the
	// first-parent commits are made again, so that branch would keep
	// the old commit.
	anc, err := git("", nil, "rev-list", "--ancestry-path", sha+"..HEAD")
	if err != nil {
		return nil, err
	}
	onChain := make(map[string]bool, len(chain))
	for _, c := range chain[1:] {
		onChain[c.SHA] = true
	}
	for _, c := range strings.Fields(anc) {
		if !onChain[c] {
			return nil, fmt.Errorf("commit %s of a merged branch comes after %s; edit the message with git", c[:min(12, len(c))], sha[:min(12, len(sha))])
		}
	}

	rewritten := make(map[string]string, len(chain))
	prev := ""
	for j, c := range chain {
		raw, err := git("", nil, "cat-file", "commit", c.SHA)
		if err != nil {
			return nil, err
		}
		header, body, _ := strings.Cut(raw, "\n\n")
		if strings.Contains("\n"+header, "\nencoding ") {
			return nil, fmt.Errorf("commit %s has an encoding header; edit the message with git", c.SHA[:12])
		}
		info, err := git("", nil, "log", "-1", "--date=raw", "--format=%T%x00%P%x00%an%x00%ae%x00%ad", c.SHA)
		if err != nil {
			return nil, err
		}
		f := strings.Split(info, "\x00")
		if len(f) != 5 {
			return nil, fmt.Errorf("git log %s: bad output", c.SHA)
		}
		parents := strings.Fields(f[1])
		message := body + "\n"
		if j == 0 {
			if message == msg {
				// The message does not change, so no commit changes.
				return map[string]string{}, nil
			}
			message = msg
		} else {
			parents[0] = prev
		}
		args := []string{"commit-tree", f[0]}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		args = append(args, "-F", "-")
		env := []string{
			"GIT_AUTHOR_NAME=" + f[2],
			"GIT_AUTHOR_EMAIL=" + f[3],
			"GIT_AUTHOR_DATE=" + f[4],
		}
		next, err := git(message, env, args...)
		if err != nil {
			return nil, err
		}
		rewritten[c.SHA] = next
		prev = next
	}

	// The update fails if HEAD moved since it was read.
	reflog := "webdiff: reword " + sha[:min(12, len(sha))]
	if branch, err := git("", nil, "symbolic-ref", "-q", "HEAD"); err == nil {
		_, err = git("", nil, "update-ref", "-m", reflog, branch, prev, head)
		if err != nil {
			return nil, err
		}
	} else {
		_, err = git("", nil, "update-ref", "--no-deref", "-m", reflog, "HEAD", prev, head)
		if err != nil {
			return nil, err
		}
	}
	return rewritten, nil
}
