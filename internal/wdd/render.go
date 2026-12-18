package wdd

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	terminal "github.com/buildkite/terminal-to-html/v3"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// This file renders the diff of one file as the diff page does today
// (docs/split/README.md, F7): the canonical `git diff --no-color` gives
// the kind and the line numbers of each line, and `git diff --color`
// through the pager of the config of wdd (delta) gives the look. The
// two are matched line by line.

// diffLine is one source line of a unified diff.
type diffLine struct {
	kind    byte // '+', '-', or ' '
	oldLine int
	newLine int
	text    string
}

var hunkHeaderRE = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseCanonical reads the lines of a `git diff --no-color` of one file.
func parseCanonical(raw []byte) []diffLine {
	out := make([]diffLine, 0, 64)
	var oldL, newL int
	inBody := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "@@ ") {
			if m := hunkHeaderRE.FindStringSubmatch(line); m != nil {
				oldL, _ = strconv.Atoi(m[1])
				newL, _ = strconv.Atoi(m[2])
				inBody = true
			}
			continue
		}
		if !inBody || line == "" || strings.HasPrefix(line, `\`) {
			continue
		}
		text := line[1:]
		switch line[0] {
		case ' ':
			out = append(out, diffLine{kind: ' ', oldLine: oldL, newLine: newL, text: text})
			oldL++
			newL++
		case '+':
			out = append(out, diffLine{kind: '+', newLine: newL, text: text})
			newL++
		case '-':
			out = append(out, diffLine{kind: '-', oldLine: oldL, text: text})
			oldL++
		}
	}
	return out
}

// firstChangedLine returns the line in the new file of the first change
// of canon.
func firstChangedLine(canon []diffLine) int {
	next := 1
	for _, l := range canon {
		switch l.kind {
		case ' ':
			next = l.newLine + 1
		case '+':
			return l.newLine
		case '-':
			return next
		}
	}
	return 1
}

// diffArgs returns the arguments of a diff of f from base to target.
func diffArgs(color string, full bool, base, target string, f changedFile) []string {
	args := []string{"diff", "--color=" + color, "--no-ext-diff", "--no-textconv"}
	if full {
		args = append(args, "-U99999")
	}
	return f.diffArgs(append(args, base, target)...)
}

// fileHeading is the heading of f when the pager gives none.
func fileHeading(f changedFile) string {
	if f.old != "" {
		return visibleText(f.old + " → " + f.path)
	}
	return visibleText(f.path)
}

// fileStat sets the line counts of fd from the numstat of f.
func (s *Server) fileStat(ctx context.Context, mirror, base, target string, f changedFile, fd *hubv1.FileDiff) {
	ns, err := s.runGit(ctx, mirror, nil, nil, f.diffArgs("diff", "--numstat", "--no-ext-diff", "--no-textconv", base, target)...)
	if err != nil {
		return
	}
	fields := strings.Fields(ns)
	switch {
	case len(fields) >= 2 && fields[0] == "-":
		fd.Binary = true
	case len(fields) >= 2:
		a, _ := strconv.Atoi(fields[0])
		r, _ := strconv.Atoi(fields[1])
		fd.Added, fd.Removed = int32(a), int32(r)
	}
}

// generatedFile returns the view of a generated file: its heading and
// line counts, with no lines.
func (s *Server) generatedFile(ctx context.Context, mirror, base, target string, f changedFile) (*hubv1.FileDiff, error) {
	fd := &hubv1.FileDiff{
		Path:      visibleText(f.path),
		OldPath:   visibleText(f.old),
		Heading:   fileHeading(f),
		Generated: true,
	}
	s.fileStat(ctx, mirror, base, target, f, fd)
	return fd, nil
}

// pager returns the pager of the git config of wdd, or "" for none.
func (s *Server) pager(ctx context.Context, mirror string) string {
	p, err := s.runGit(ctx, mirror, nil, nil, "var", "GIT_PAGER")
	if err != nil {
		return ""
	}
	switch p = strings.TrimSpace(p); p {
	case "", "cat", "less", "more":
		return ""
	}
	return p
}

// renderFile renders the diff of file from base to target in the mirror.
// It returns nil if the file has no diff.
func (s *Server) renderFile(ctx context.Context, mirror, pager, base, target string, file changedFile, cols int, full bool) (*hubv1.FileDiff, error) {
	raw, err := s.runGitBytes(ctx, mirror, nil, nil, diffArgs("never", full, base, target, file)...)
	if err != nil {
		return nil, err
	}
	canon := parseCanonical(raw)
	fd := &hubv1.FileDiff{
		Path:             visibleText(file.path),
		OldPath:          visibleText(file.old),
		Heading:          fileHeading(file),
		FirstChangedLine: int32(firstChangedLine(canon)),
	}
	s.fileStat(ctx, mirror, base, target, file, fd)
	if len(canon) == 0 && !fd.Binary {
		// A mode change or an empty file: nothing to show but the
		// heading.
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, nil
		}
	}
	colored, err := s.runGitBytes(ctx, mirror, nil, nil, diffArgs("always", full, base, target, file)...)
	if err != nil {
		return nil, err
	}
	if pager != "" {
		if out, err := runPager(ctx, mirror, pager, colored, cols, s.cfg.GitConfig); err == nil {
			colored = out
		}
	}
	screen, err := terminal.NewScreen(terminal.WithMaxSize(cols, 0))
	if err != nil {
		return nil, err
	}
	screen.Write(colored)
	lines := screen.StyledLines()
	if heading, rest := extractHeading(lines); heading != "" {
		fd.Heading = visibleText(heading)
		lines = rest
	}
	fd.Lines = zipLines(lines, canon)
	if len(fd.Lines) == 0 {
		// A change with no lines, for example a rename with no other
		// change, still gets the anchor of a comment on the file.
		fd.Lines = []*hubv1.DiffLine{
			{
				Kind: hubv1.DiffLineKind_DIFF_LINE_KIND_FILE_ANCHOR,
				Code: &hubv1.StyledLine{},
			},
		}
	}
	return fd, nil
}

// runPager runs the pager on the colored diff in, with the width cols.
// Wrapping is off for delta, so that each source line is one line.
func runPager(ctx context.Context, dir, pager string, in []byte, cols int, globalConfig string) ([]byte, error) {
	cmdline := pager
	if strings.Contains(pager, "delta") {
		cmdline = fmt.Sprintf("%s --width %d --wrap-max-lines 0", pager, cols)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdline)
	cmd.Dir = dir
	cmd.Env = gitEnv(globalConfig, fmt.Sprintf("COLUMNS=%d", cols), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	cmd.Stdin = bytes.NewReader(in)
	return cmd.Output()
}

// extractHeading removes the file heading of delta (the name of the file
// and the line below it) from lines, and returns its text. It returns ""
// and lines if the lines do not start with a heading.
func extractHeading(lines []terminal.StyledLine) (string, []terminal.StyledLine) {
	i := 0
	for i < len(lines) && isVisuallyBlank(lineText(lines[i])) {
		i++
	}
	if i >= len(lines) {
		return "", lines
	}
	heading := strings.TrimSpace(lineText(lines[i]))
	if heading == "" || isSeparatorOnly(heading) {
		return "", lines
	}
	j := i + 1
	if j < len(lines) && isSeparatorOnly(strings.TrimSpace(lineText(lines[j]))) {
		j++
	}
	return heading, lines[j:]
}

// zipLines matches the styled lines with the canonical lines. A styled
// line that is not the next canonical line is a decoration. The first
// decoration is the file anchor.
func zipLines(lines []terminal.StyledLine, canon []diffLine) []*hubv1.DiffLine {
	var out []*hubv1.DiffLine
	anchor := false
	ci := 0
	for _, line := range lines {
		if ci < len(canon) && matchesCanonical(lineText(line), canon[ci].text) {
			c := canon[ci]
			ci++
			dl := &hubv1.DiffLine{
				OldLine: int32(c.oldLine),
				NewLine: int32(c.newLine),
			}
			switch c.kind {
			case '+':
				dl.Kind = hubv1.DiffLineKind_DIFF_LINE_KIND_ADD
			case '-':
				dl.Kind = hubv1.DiffLineKind_DIFF_LINE_KIND_DELETE
			default:
				dl.Kind = hubv1.DiffLineKind_DIFF_LINE_KIND_CONTEXT
			}
			gutter, code, ok := splitGutter(line)
			if !ok && c.kind != ' ' {
				gutter, code = splitAtBackground(line)
			} else if !ok {
				code = line
			}
			if len(gutter) > 0 {
				dl.Gutter = protoLine(gutter, noLinks)
			}
			dl.Code = protoLine(code, noLinks)
			out = append(out, dl)
			continue
		}
		dl := &hubv1.DiffLine{
			Kind: hubv1.DiffLineKind_DIFF_LINE_KIND_DECORATION,
			Code: protoLine(line, noLinks),
		}
		if !anchor {
			anchor = true
			dl.Kind = hubv1.DiffLineKind_DIFF_LINE_KIND_FILE_ANCHOR
		}
		out = append(out, dl)
	}
	return out
}

// matchesCanonical reports whether a styled line has the text of a
// canonical line. delta puts a gutter before the text, and never text
// after it, so a suffix test is sufficient. Runs of white space are
// collapsed, because the emulator changes tabs to spaces. An empty source
// line matches a line that is only "+" or "-" (git), or a gutter with two
// or more separators (delta).
func matchesCanonical(visible, canonText string) bool {
	if stripped := strings.TrimSpace(canonText); stripped != "" {
		return strings.HasSuffix(collapseWS(visible), collapseWS(stripped))
	}
	trimmed := strings.TrimSpace(visible)
	if trimmed == "+" || trimmed == "-" {
		return true
	}
	seps := 0
	for _, r := range trimmed {
		switch r {
		case '⋮', '│', '┊', '⎜', '▏', '|':
			seps++
		}
	}
	return seps >= 2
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

// isSeparatorOnly reports whether text is only box-drawing characters
// and white space.
func isSeparatorOnly(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		switch {
		case r == ' ', r == '\t':
		case r == '─', r == '━', r == '│', r == '┊', r == '⋮':
		case r == '┌', r == '┐', r == '└', r == '┘', r == '├', r == '┤', r == '┬', r == '┴', r == '┼':
		default:
			return false
		}
	}
	return true
}

// isVisuallyBlank reports whether a line has no text, or only a gutter
// of line numbers.
func isVisuallyBlank(s string) bool {
	text := strings.TrimSpace(s)
	for _, r := range text {
		switch {
		case r == ' ', r >= '0' && r <= '9':
		case r == '⋮', r == '┊', r == '│':
		default:
			return false
		}
	}
	return true
}

// splitGutter splits the gutter of delta from a line, after the first
// "│". ok is false if the line has no "│".
func splitGutter(line terminal.StyledLine) (gutter, code terminal.StyledLine, ok bool) {
	const sep = "│"
	for i, r := range line {
		j := strings.Index(r.Text, sep)
		if j < 0 {
			continue
		}
		cut := j + len(sep)
		gutter = append(gutter, line[:i]...)
		gutter = append(gutter, terminal.Run{
			Text:  r.Text[:cut],
			Style: r.Style,
			Link:  r.Link,
		})
		if cut < len(r.Text) {
			code = append(code, terminal.Run{
				Text:  r.Text[cut:],
				Style: r.Style,
				Link:  r.Link,
			})
		}
		code = append(code, line[i+1:]...)
		return gutter, code, true
	}
	return nil, nil, false
}

// splitAtBackground splits a line of plain git output at the first run
// with a background color.
func splitAtBackground(line terminal.StyledLine) (prefix, rest terminal.StyledLine) {
	for i, r := range line {
		if r.Style.BG.Kind != terminal.ColorDefault {
			return line[:i], line[i:]
		}
	}
	return nil, line
}
