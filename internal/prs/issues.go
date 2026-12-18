package prs

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The home view shows the GitHub issues of each branch on the line of
// the branch. They come from two sources:
//
//   - The commits of the branch that are not on main. A line of a commit
//     message such as "Updates #123" or "Fixes tailscale/corp#45" names
//     issues.
//   - A list that the user writes on the home page. The user can write
//     the list when the commits name no issue. branchIssues keeps it.

// Issue identifies a GitHub issue or pull request.
type Issue struct {
	// Repo is the "owner/name" of the GitHub repo. It is "" for a
	// reference such as "#123" that is relative to a repo that is not
	// known yet (see resolve).
	Repo   string
	Number int
}

// String returns the full form of r, for example "tailscale/corp#123".
func (r Issue) String() string {
	return r.Repo + "#" + strconv.Itoa(r.Number)
}

// URL returns the GitHub page of r. GitHub sends the issue URL of a pull
// request to the pull request.
func (r Issue) URL() string {
	return "https://github.com/" + r.Repo + "/issues/" + strconv.Itoa(r.Number)
}

// issueAliases are short names for the main repos.
var issueAliases = map[string]string{
	"corp": "tailscale/corp",
	"oss":  "tailscale/tailscale",
}

// label returns the text that shows r on a line about the repo base:
// "#123" for an issue of base, "corp#123" or "oss#123" for an issue of
// a repo in issueAliases, or else "owner/name#123". base is "" when the
// line is about more than one repo.
func (r Issue) Label(base string) string {
	n := "#" + strconv.Itoa(r.Number)
	if r.Repo == base && base != "" {
		return n
	}
	for alias, repo := range issueAliases {
		if r.Repo == repo {
			return alias + n
		}
	}
	return r.Repo + n
}

// resolve returns r with base as its repo if r is relative. It returns
// false if r is relative and base is "".
func (r Issue) Resolve(base string) (Issue, bool) {
	if r.Repo != "" {
		return r, true
	}
	if base == "" {
		return Issue{}, false
	}
	r.Repo = base
	return r, true
}

var repoPartRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// ParseIssue parses one reference: "#123", "123", "corp#123",
// "oss#123", "owner/name#123", or the URL of a GitHub issue or pull
// request. A reference with no repo has Repo "".
func ParseIssue(tok string) (Issue, bool) {
	tok = strings.TrimRight(tok, ".,:;)!")
	tok = strings.TrimLeft(tok, "(")
	if rest, ok := strings.CutPrefix(tok, "https://github.com/"); ok {
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) != 4 || (parts[2] != "issues" && parts[2] != "pull") {
			return Issue{}, false
		}
		ref, ok := ParseIssue(parts[0] + "/" + parts[1] + "#" + parts[3])
		return ref, ok
	}
	repo, num, hasHash := strings.Cut(tok, "#")
	if !hasHash {
		repo, num = "", tok
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 || strings.HasPrefix(num, "+") {
		return Issue{}, false
	}
	switch {
	case repo == "":
	case issueAliases[repo] != "":
		repo = issueAliases[repo]
	default:
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || !repoPartRE.MatchString(owner) || !repoPartRE.MatchString(name) {
			return Issue{}, false
		}
	}
	return Issue{
		Repo:   repo,
		Number: n,
	}, true
}

// issueSeparators splits a list of references.
var issueSeparators = regexp.MustCompile(`[\s,;]+`)

// ParseIssueList parses the list that a user writes, with base as the
// repo of a reference with no repo. It returns an error for a word that
// is not a reference.
func ParseIssueList(s, base string) ([]Issue, error) {
	var out []Issue
	for _, tok := range issueSeparators.Split(strings.TrimSpace(s), -1) {
		if tok == "" {
			continue
		}
		ref, ok := ParseIssue(tok)
		if !ok {
			return nil, fmt.Errorf("%q is not an issue number", tok)
		}
		ref, ok = ref.Resolve(base)
		if !ok {
			return nil, fmt.Errorf("%q has no repo; write it as owner/name#N", tok)
		}
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out, nil
}

// issueLineRE matches a line of a commit message that names issues, for
// example "Updates #123" or "Fixes: tailscale/corp#45, #46".
var issueLineRE = regexp.MustCompile(`(?i)^\s*(?:updates?|fix(?:es|ed)?|close[sd]?|resolve[sd]?|refs?|see|related to|part of)\s*:?\s+(.+)$`)

// CommitIssues returns the issues that the lines of the commit
// message msg name. A reference with no repo has Repo "".
func CommitIssues(msg string) []Issue {
	var out []Issue
	for line := range strings.Lines(msg) {
		m := issueLineRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		for _, tok := range issueSeparators.Split(m[1], -1) {
			// A bare number is not a reference in a commit message.
			if !strings.Contains(tok, "#") && !strings.HasPrefix(tok, "https://") {
				continue
			}
			if ref, ok := ParseIssue(tok); ok && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// Store keeps the issues that the user wrote for each
// branch, in a JSON file. The file holds a map of the branch name to
// the full forms of the issues, for example "tailscale/corp#123".
type Store struct {
	path string

	mu       sync.Mutex
	branches map[string][]string
}

// LoadStore reads the store in the file at path. A missing file is an
// empty store.
func LoadStore(path string) *Store {
	s := &Store{
		path:     path,
		branches: make(map[string][]string),
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("branch issues: %v", err)
		}
		return s
	}
	if err := json.Unmarshal(b, &s.branches); err != nil || s.branches == nil {
		log.Printf("branch issues: bad file %s: %v", path, err)
		s.branches = make(map[string][]string)
	}
	return s
}

// Get returns the issues of branch.
func (s *Store) Get(branch string) []Issue {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Issue
	for _, v := range s.branches[branch] {
		if ref, ok := ParseIssue(v); ok && ref.Repo != "" {
			out = append(out, ref)
		}
	}
	return out
}

// Branches returns the branches that have issues.
func (s *Store) Branches() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for b := range s.branches {
		out = append(out, b)
	}
	slices.Sort(out)
	return out
}

// Set replaces the issues of branch, and saves the file. An empty list
// removes the branch.
func (s *Store) Set(branch string, refs []Issue) error {
	if s == nil {
		return errors.New("no store for branch issues")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(refs) == 0 {
		delete(s.branches, branch)
	} else {
		v := make([]string, len(refs))
		for i, ref := range refs {
			v[i] = ref.String()
		}
		s.branches[branch] = v
	}
	return s.saveLocked()
}

// Rename gives the issues of branch from to branch to.
func (s *Store) Rename(from, to string) error {
	if s == nil || from == to {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.branches[from]
	if !ok {
		return nil
	}
	delete(s.branches, from)
	s.branches[to] = v
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.branches, "", "\t")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	return writeFileAtomic(s.path, b)
}

// IssueLine reports whether a line of a commit message can name issues
// (see CommitIssues). The sandbox sends only these lines of each commit
// message.
func IssueLine(line string) bool {
	return issueLineRE.MatchString(strings.TrimSpace(line))
}

// writeFileAtomic writes b to path with a rename, so that a reader sees
// the old or the new file.
func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
