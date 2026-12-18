package wdd

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// changedFile is a file that a diff changes.
type changedFile struct {
	// path is the path after the change.
	path string
	// old is the path before the change if the change renames the
	// file, else "".
	old string
}

// diffArgs returns args with the options and the pathspec that make
// `git diff` show only the change of f. The pathspec of a renamed file
// has the two paths: with only the new path, git cannot find the
// rename, and shows an added file. All the diff commands of a file find
// renames (-M), so that they agree with changedFiles also if
// diff.renames is false.
func (f changedFile) diffArgs(args ...string) []string {
	args = append(args, "-M", "--")
	if f.old != "" {
		args = append(args, f.old)
	}
	return append(args, f.path)
}

// changedFiles returns the files that change from base to target.
func (s *Server) changedFiles(ctx context.Context, m, base, target string) ([]changedFile, error) {
	out, err := s.runGitBytes(ctx, m, nil, nil, "diff", "--name-status", "-z", "-M", "--no-ext-diff", base, target)
	if err != nil {
		return nil, err
	}
	return parseNameStatus(string(out)), nil
}

// parseNameStatus parses the output of `git diff --name-status -z`.
// Each entry is the status and a NUL, then the path and a NUL. A rename
// (R) or a copy (C) has the old path and then the new path.
func parseNameStatus(out string) []changedFile {
	fields := strings.Split(out, "\x00")
	var files []changedFile
	for i := 0; i+1 < len(fields); {
		status := fields[i]
		if status == "" {
			break
		}
		switch status[0] {
		case 'R', 'C':
			if i+2 >= len(fields) {
				return files
			}
			f := changedFile{
				path: fields[i+2],
			}
			// A copy does not change the old file, so it is only the
			// new file.
			if status[0] == 'R' {
				f.old = fields[i+1]
			}
			files = append(files, f)
			i += 3
		default:
			files = append(files, changedFile{
				path: fields[i+1],
			})
			i += 2
		}
	}
	return files
}

// A file is generated if its linguist-generated attribute is set (as on
// GitHub), or if it has no such attribute and a comment line near its
// start has "Code generated" and then "DO NOT EDIT" (the Go convention,
// https://go.dev/s/generatedcode). The views do not render the lines of
// a generated file until a client asks for them. As the webdiff of
// today, this follows docs/generated-files.md of the main checkout.

// generatedHeaderLimit is the number of bytes at the start of a file in
// which generatedHeaderRE must match.
const generatedHeaderLimit = 8 << 10

var generatedHeaderRE = regexp.MustCompile(`(?m)^[ \t]*(//|#|/\*|\*|--|;|<!--)[ \t]*Code generated .*DO NOT EDIT`)

// generatedFiles returns the files of files that are generated, in the
// diff from base to target in the mirror m. The attributes come from
// the .gitattributes files of target. The blobs must be in the mirror
// (see renderFiles): this does not fetch them.
func (s *Server) generatedFiles(ctx context.Context, m, base, target string, files []changedFile) map[string]bool {
	gen := map[string]bool{}
	if len(files) == 0 {
		return gen
	}
	var in bytes.Buffer
	for _, f := range files {
		in.WriteString(f.path)
		in.WriteByte(0)
	}
	out, err := s.runGitBytes(ctx, m, in.Bytes(), nil, "check-attr", "-z", "--stdin", "--source="+target, "linguist-generated")
	if err != nil {
		return gen
	}
	// The output is <path> NUL <attribute> NUL <value> NUL for each
	// path.
	attrs := map[string]string{}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		attrs[fields[i]] = fields[i+2]
	}
	var check []string
	for _, f := range files {
		switch attrs[f.path] {
		case "set", "true":
			gen[f.path] = true
		case "unset", "false":
			// The user says that the file is not generated.
		default:
			if !strings.ContainsAny(f.path, "\n\r") {
				check = append(check, f.path)
			}
		}
	}
	for _, f := range s.generatedHeaders(ctx, m, base, target, check) {
		gen[f] = true
	}
	return gen
}

// generatedHeaders returns the files of files whose version in target,
// or in base if target does not have the file, starts with a
// generated-code comment.
func (s *Server) generatedHeaders(ctx context.Context, m, base, target string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, gitSafety...), "cat-file", "--batch")...)
	cmd.Dir = m
	// No lazy fetch for each object: the caller fetched the blobs.
	cmd.Env = gitEnv(s.cfg.GitConfig, "GIT_NO_LAZY_FETCH=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil
	}
	defer cmd.Wait()
	// Write the requests in another goroutine: git stops reading them
	// when nobody reads its output.
	go func() {
		defer stdin.Close()
		bw := bufio.NewWriter(stdin)
		for _, f := range files {
			fmt.Fprintf(bw, "%s:%s\n%s:%s\n", target, f, base, f)
		}
		bw.Flush()
	}()
	var gen []string
	br := bufio.NewReader(stdout)
	for _, f := range files {
		var head []byte
		found := false
		for range 2 {
			h, ok, err := readBatchObject(br, generatedHeaderLimit)
			if err != nil {
				cmd.Process.Kill()
				return gen
			}
			if ok && !found {
				head, found = h, true
			}
		}
		if found && generatedHeaderRE.Match(head) {
			gen = append(gen, f)
		}
	}
	return gen
}

// readBatchObject reads one object from the output of `git cat-file
// --batch`. It returns the first limit bytes of the object, and false if
// the object does not exist.
func readBatchObject(br *bufio.Reader, limit int64) (head []byte, ok bool, err error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, false, err
	}
	// The header is "<oid> <type> <size>", or "<name> missing".
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return nil, false, nil
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return nil, false, nil
	}
	n := min(size, limit)
	head = make([]byte, n)
	if _, err := io.ReadFull(br, head); err != nil {
		return nil, false, err
	}
	// Discard the remainder of the object and the newline after it.
	if _, err := io.CopyN(io.Discard, br, size-n+1); err != nil {
		return nil, false, err
	}
	return head, true, nil
}
