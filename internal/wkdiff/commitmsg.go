package wkdiff

import (
	"context"
	"fmt"
	"strings"
)

// CommitMessagePath is the path of the commit message in the diff of a
// commit. As in Gerrit, the message is the first file of the diff: an
// added file with the message only, so that the views show it with line
// numbers and you can comment on its lines. The path starts with "/", so
// it cannot be the path of a file in the repo.
const CommitMessagePath = "/COMMIT_MSG"

// commitMessageFile returns the file CommitMessagePath of commit.
func commitMessageFile(ctx context.Context, repo *Repo, commit string) (*File, error) {
	out, err := runGit(ctx, repo.Top, nil, "show", "-s", "--format=%B", commit, "--")
	if err != nil {
		return nil, err
	}
	msg := strings.TrimRight(strings.ToValidUTF8(string(out), "\uFFFD"), "\n")
	lines := strings.Split(msg, "\n")

	h := &Hunk{
		NewStart: 1,
		Range:    fmt.Sprintf("-0,0 +1,%d", len(lines)),
	}
	for i, l := range lines {
		h.Lines = append(h.Lines, Line{
			Kind: '+',
			New:  i + 1,
			Text: l,
		})
	}
	return &File{
		Path:   CommitMessagePath,
		Status: 'A',
		Added:  len(lines),
		Hunks: []*Hunk{
			h,
		},
	}, nil
}
