package wkdiff

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
)

// Line is one line of the body of a hunk.
type Line struct {
	Kind byte // '+', '-', or ' '
	Old  int  // the line in the old file, or 0 for an addition
	New  int  // the line in the new file, or 0 for a deletion
	// Text is the canonical text, without the prefix. It is valid
	// UTF-8 and can have hidden characters.
	Text string
	// Gutter and Code are the styled parts of the line from git and
	// the pager, if their text matched Text. Code is nil otherwise.
	Gutter []Run
	Code   []Run
	// Fill is the background to the right edge, if the pager set one.
	Fill    Color
	HasFill bool
}

// Hunk is one hunk of a file.
type Hunk struct {
	OldStart, NewStart int
	Range              string // "-12,7 +12,8"
	Context            string // the text after the second "@@"
	Lines              []Line
}

// File is the diff of one file.
type File struct {
	Path    string
	OldPath string // for a rename or a copy, else ""
	Status  byte   // 'A', 'M', 'D', 'R', or 'C'
	Binary  bool
	Added   int
	Removed int
	Meta    []string // for example "mode 100644 → 100755"
	Hunks   []*Hunk
	// Images are the old and the new image of a binary image file,
	// with Options.Images.
	Images []FileImage
}

// Diff is the diff of a range.
type Diff struct {
	Files   []*File
	Added   int
	Removed int
	// Filter is the command that colored the diff, or "" for the
	// colors of git.
	Filter string
	// Plain is the number of lines that show the canonical text without
	// styles, because the styled text did not match.
	Plain int
}

// Options change how Compute works.
type Options struct {
	// NoFilter uses the colors of git, and not the delta config.
	NoFilter bool
	// Workers is the number of filter processes. 0 means 4.
	Workers int
	// Paths limits the diff to these paths (a file and its old name).
	Paths []string
	// Images reads the images of the binary image files, to show them.
	Images bool
}

// Compute makes the diff of rg in repo.
func Compute(ctx context.Context, repo *Repo, rg *Range, opts Options) (*Diff, error) {
	base := []string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--src-prefix=a/", "--dst-prefix=b/"}
	var canon, colored []byte
	var filter string
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		var err error
		canon, err = runGit(gctx, repo.Top, rg.Env, append(append(base, "--no-color", rg.Base, rg.Target, "--"), opts.Paths...)...)
		return err
	})
	g.Go(func() error {
		var err error
		colored, err = runGit(gctx, repo.Top, rg.Env, append(append(base, "--color=always", rg.Base, rg.Target, "--"), opts.Paths...)...)
		return err
	})
	if !opts.NoFilter {
		g.Go(func() error {
			filter = diffFilter(gctx, repo, rg.Env)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	canonLines := splitLines(strings.ToValidUTF8(string(canon), "\uFFFD"))
	colorLines := splitLines(string(colored))
	d := &Diff{}
	if len(colorLines) != len(canonLines) {
		colorLines = nil
	} else if filter != "" {
		workers := opts.Workers
		if workers <= 0 {
			workers = 4
		}
		if out, ok := runFilter(ctx, repo.Top, filter, canonLines, colorLines, workers); ok {
			colorLines = out
			d.Filter = filter
		}
	}
	d.Files = parseFiles(canonLines, colorLines)
	if opts.Images {
		loadImages(ctx, repo, rg, d)
	}
	for _, f := range d.Files {
		d.Added += f.Added
		d.Removed += f.Removed
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.Code == nil && colorLines != nil {
					d.Plain++
				}
			}
		}
	}
	// The commit message is the first file of a commit, as in Gerrit.
	// It does not count in the size of the diff.
	if rg.Scope == ScopeCommit && len(opts.Paths) == 0 {
		mf, err := commitMessageFile(ctx, repo, rg.Target)
		if err != nil {
			return nil, err
		}
		d.Files = append([]*File{mf}, d.Files...)
	}
	return d, nil
}

// ListFiles returns the files of the diff of rg with their sizes, but
// without their lines. It is cheaper than Compute: one git diff, with no
// colors and no pager. As in Compute, the commit message is the first
// file of a commit.
func ListFiles(ctx context.Context, repo *Repo, rg *Range) ([]*File, error) {
	out, err := runGit(ctx, repo.Top, rg.Env, "diff", "--no-ext-diff", "--no-textconv", "-M", "--src-prefix=a/", "--dst-prefix=b/",
		"--no-color", rg.Base, rg.Target, "--")
	if err != nil {
		return nil, err
	}
	files := parseFiles(splitLines(strings.ToValidUTF8(string(out), "\uFFFD")), nil)
	for _, f := range files {
		f.Hunks = nil
	}
	if rg.Scope == ScopeCommit {
		mf, err := commitMessageFile(ctx, repo, rg.Target)
		if err != nil {
			return nil, err
		}
		mf.Hunks = nil
		files = append([]*File{mf}, files...)
	}
	return files, nil
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// diffFilter returns the command that colors a diff without a change to
// its lines: interactive.diffFilter, or the delta of core.pager with
// --color-only. It returns "" if there is none.
func diffFilter(ctx context.Context, repo *Repo, env []string) string {
	f, err := repo.git(ctx, env, "config", "--get", "interactive.diffFilter")
	if err != nil || f == "" {
		p, err := repo.git(ctx, env, "var", "GIT_PAGER")
		if err != nil || !strings.Contains(p, "delta") {
			return ""
		}
		f = p + " --color-only"
	}
	if strings.Contains(f, "delta") {
		// delta cuts lines longer than 512 bytes by default. wk
		// wraps them.
		f += " --max-line-length 0"
	}
	return f
}

// runFilter runs filter on the colored lines, one process for each group
// of files, at the same time. It returns false if a process failed or
// changed the number of lines.
func runFilter(ctx context.Context, dir, filter string, canon, colored []string, workers int) ([]string, bool) {
	// Cut at file boundaries into chunks of about the same size.
	var starts []int
	for i, l := range canon {
		if strings.HasPrefix(l, "diff --git ") {
			starts = append(starts, i)
		}
	}
	if len(starts) == 0 || starts[0] != 0 {
		starts = append([]int{0}, starts...)
	}
	target := len(colored)/workers + 1
	var chunks [][2]int
	begin := 0
	for _, s := range starts[1:] {
		if s-begin >= target {
			chunks = append(chunks, [2]int{begin, s})
			begin = s
		}
	}
	chunks = append(chunks, [2]int{begin, len(colored)})

	out := make([][]string, len(chunks))
	var wg sync.WaitGroup
	ok := true
	var mu sync.Mutex
	for i, c := range chunks {
		wg.Go(func() {
			in := strings.Join(colored[c[0]:c[1]], "\n") + "\n"
			cmd := exec.CommandContext(ctx, "sh", "-c", filter)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
			cmd.Stdin = strings.NewReader(in)
			res, err := cmd.Output()
			lines := splitLines(string(res))
			if err != nil || len(lines) != c[1]-c[0] {
				mu.Lock()
				ok = false
				mu.Unlock()
				return
			}
			out[i] = lines
		})
	}
	wg.Wait()
	if !ok {
		return nil, false
	}
	all := make([]string, 0, len(colored))
	for _, o := range out {
		all = append(all, o...)
	}
	return all, true
}

var hunkRE = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$`)

// parseFiles reads the canonical lines of a diff. colored, if not nil,
// has the styled version of each line.
func parseFiles(canon, colored []string) []*File {
	var files []*File
	var f *File
	var h *Hunk
	var oldL, newL int
	inHeader := false
	for i, line := range canon {
		if strings.HasPrefix(line, "diff --git ") {
			f = &File{Status: 'M'}
			f.OldPath, f.Path = gitHeaderPaths(strings.TrimPrefix(line, "diff --git "))
			if f.OldPath == f.Path {
				f.OldPath = ""
			}
			files = append(files, f)
			h = nil
			inHeader = true
			continue
		}
		if f == nil {
			continue
		}
		if inHeader {
			switch {
			case strings.HasPrefix(line, "@@ "):
				inHeader = false
			case strings.HasPrefix(line, "new file mode"):
				f.Status = 'A'
				continue
			case strings.HasPrefix(line, "deleted file mode"):
				f.Status = 'D'
				continue
			case strings.HasPrefix(line, "rename from "):
				f.Status = 'R'
				f.OldPath = strings.TrimPrefix(line, "rename from ")
				continue
			case strings.HasPrefix(line, "rename to "):
				f.Path = strings.TrimPrefix(line, "rename to ")
				continue
			case strings.HasPrefix(line, "copy from "):
				f.Status = 'C'
				f.OldPath = strings.TrimPrefix(line, "copy from ")
				continue
			case strings.HasPrefix(line, "copy to "):
				f.Path = strings.TrimPrefix(line, "copy to ")
				continue
			case strings.HasPrefix(line, "old mode "):
				f.Meta = append(f.Meta, "mode "+strings.TrimPrefix(line, "old mode "))
				continue
			case strings.HasPrefix(line, "new mode "):
				if n := len(f.Meta); n > 0 {
					f.Meta[n-1] += " → " + strings.TrimPrefix(line, "new mode ")
				}
				continue
			case strings.HasPrefix(line, "Binary files "):
				f.Binary = true
				continue
			case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
				p := strings.TrimSuffix(line[4:], "\t")
				if p != "/dev/null" {
					if strings.HasPrefix(line, "--- ") {
						if f.Status == 'R' || f.Status == 'C' {
							f.OldPath = strings.TrimPrefix(p, "a/")
						}
					} else {
						f.Path = strings.TrimPrefix(p, "b/")
					}
				}
				continue
			default:
				continue
			}
		}
		if strings.HasPrefix(line, "@@ ") {
			m := hunkRE.FindStringSubmatch(line)
			if m == nil {
				h = nil
				continue
			}
			oldL, _ = strconv.Atoi(m[1])
			newL, _ = strconv.Atoi(m[2])
			end := strings.Index(line[3:], " @@")
			h = &Hunk{
				OldStart: oldL,
				NewStart: newL,
				Range:    line[3 : 3+max(end, 0)],
				Context:  m[3],
			}
			f.Hunks = append(f.Hunks, h)
			continue
		}
		if h == nil || line == "" {
			continue
		}
		kind := line[0]
		l := Line{
			Kind: kind,
			Text: line[1:],
		}
		switch kind {
		case ' ':
			l.Old, l.New = oldL, newL
			oldL++
			newL++
		case '+':
			l.New = newL
			newL++
			f.Added++
		case '-':
			l.Old = oldL
			oldL++
			f.Removed++
		default:
			continue // "\ No newline at end of file"
		}
		if colored != nil {
			sl := parseStyled(colored[i])
			if g, c, ok := splitStyled(sl, kind, l.Text); ok {
				l.Gutter, l.Code = g, c
				l.Fill, l.HasFill = sl.Fill, sl.HasFill
			}
		}
		h.Lines = append(h.Lines, l)
	}
	for _, f := range files {
		if f.Status == 'M' && f.OldPath != "" {
			f.Status = 'R'
		}
	}
	return files
}

// gitHeaderPaths reads the paths of "a/X b/Y". It is only a fallback for
// a file with no "---" and "+++" lines, such as a binary file.
func gitHeaderPaths(s string) (oldPath, newPath string) {
	if n := len(s); n%2 == 1 && strings.HasPrefix(s, "a/") {
		half := (n - 1) / 2
		if a, b := s[:half], s[half+1:]; strings.HasPrefix(b, "b/") && a[2:] == b[2:] {
			return a[2:], b[2:]
		}
	}
	if i := strings.LastIndex(s, " b/"); i >= 0 {
		return strings.TrimPrefix(s[:i], "a/"), s[i+3:]
	}
	return s, s
}

// splitStyled splits a styled body line into the gutter of delta (up to
// the first "│", if there is one) and the code after the prefix. ok is
// false if the text of the line is not the canonical text, or if the
// canonical text has hidden characters. Then the caller shows the
// canonical text with marks.
func splitStyled(sl StyledLine, prefix byte, text string) (gutter, code []Run, ok bool) {
	if strings.ContainsFunc(text, hiddenRune) {
		return nil, nil, false
	}
	v := sl.Text()
	try := func(at int) bool {
		rest := v[at:]
		if rest == "" || rest[0] != prefix || !sameText(rest[1:], text) {
			return false
		}
		gutter, _ = cutRuns(sl.Runs, at)
		_, code = cutRuns(sl.Runs, at+1)
		return true
	}
	if i := strings.Index(v, "│"); i >= 0 && try(i+len("│")) {
		return gutter, code, true
	}
	if try(0) {
		return nil, code, true
	}
	return nil, nil, false
}

// sameText compares two texts with each run of white space as one space,
// because the pager can change tabs to spaces.
func sameText(a, b string) bool {
	return collapseWS(strings.TrimRight(a, " \t")) == collapseWS(strings.TrimRight(b, " \t"))
}

func collapseWS(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inWS := false
	for _, r := range s {
		if r == ' ' || r == '\t' {
			if !inWS {
				b.WriteByte(' ')
				inWS = true
			}
			continue
		}
		b.WriteRune(r)
		inWS = false
	}
	return b.String()
}

// cutRuns splits runs at a byte offset of their text.
func cutRuns(runs []Run, at int) (left, right []Run) {
	pos := 0
	for i, r := range runs {
		if pos+len(r.Text) <= at {
			pos += len(r.Text)
			continue
		}
		k := at - pos
		if k > 0 {
			left = append(append(left, runs[:i]...), Run{
				Text:  r.Text[:k],
				Style: r.Style,
			})
		} else {
			left = append(left, runs[:i]...)
		}
		right = append(right, Run{
			Text:  r.Text[k:],
			Style: r.Style,
		})
		return left, append(right, runs[i+1:]...)
	}
	// The cut is at the end. right is empty but not nil, because a nil
	// Code means "no styled text".
	return runs, []Run{}
}
