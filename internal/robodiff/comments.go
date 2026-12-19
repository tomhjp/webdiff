package robodiff

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Comment is a review comment on one line of the diff.
type Comment struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	// Side is "new" for a line of the new file (an addition or a
	// context line), or "old" for a deletion.
	Side    string    `json:"side"`
	Line    int       `json:"line"`
	Code    string    `json:"code"` // the text of the line
	Text    string    `json:"text"`
	Created time.Time `json:"created"`
}

// Key returns the key of the line of the comment.
func (c Comment) Key() string { return lineKey(c.Path, c.Side, c.Line) }

func lineKey(path, side string, line int) string {
	return fmt.Sprintf("%s\x00%s\x00%d", path, side, line)
}

// commentStore keeps the comments of one checkout in a JSON file. Each
// robo process reads the file again for each change, so the diff view,
// the comment box, and the comment view can change it at any time.
type commentStore struct {
	path string
}

func newCommentStore(repo *Repo) *commentStore {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return &commentStore{
		path: filepath.Join(dir, "robo", "comments", repo.key+".json"),
	}
}

func (s *commentStore) load() []Comment {
	b, err := os.ReadFile(s.path)
	if err != nil {
		return nil
	}
	var cs []Comment
	json.Unmarshal(b, &cs)
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].Path != cs[j].Path {
			return cs[i].Path < cs[j].Path
		}
		return cs[i].Line < cs[j].Line
	})
	return cs
}

func (s *commentStore) save(cs []Comment) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cs, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", s.path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *commentStore) add(c Comment) error {
	var b [6]byte
	rand.Read(b[:])
	c.ID = hex.EncodeToString(b[:])
	c.Created = time.Now()
	return s.save(append(s.load(), c))
}

func (s *commentStore) remove(id string) error {
	cs := s.load()
	out := cs[:0]
	for _, c := range cs {
		if c.ID != id {
			out = append(out, c)
		}
	}
	return s.save(out)
}

// stamp returns a value that changes when the file changes.
func (s *commentStore) stamp() string {
	fi, err := os.Stat(s.path)
	if err != nil {
		return ""
	}
	return fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
}

// formatReview returns the comments as text for an agent, as rexdiff and
// webdiff send them.
func formatReview(cs []Comment) string {
	var b strings.Builder
	b.WriteString("Review comments on the diff:\n\n")
	for _, c := range cs {
		side := ""
		if c.Side == "old" {
			side = " (deleted line)"
		}
		fmt.Fprintf(&b, "%s:%d%s\n", c.Path, c.Line, side)
		if code := strings.TrimSpace(c.Code); code != "" {
			fmt.Fprintf(&b, "> %s\n", code)
		}
		b.WriteString(strings.TrimSpace(c.Text))
		b.WriteString("\n\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}
