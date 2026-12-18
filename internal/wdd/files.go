package wdd

import (
	"context"
	"errors"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
)

// The file view, as /file/ of the web UI. A directory is the listing of
// the disk of the sandbox, with ignored files and dotfiles, as today. A
// file is the blob of the snapshot of the working tree when it has the
// file, else the file on the disk (for example an ignored file).

const (
	// maxRenderFile is the largest file that the view renders, as
	// fileMaxRenderBytes of the web UI.
	maxRenderFile = 2 << 20
	// maxRawFile is the largest file that GetRawFile returns.
	maxRawFile = 20 << 20
	// binarySniff is how much of a file the binary test reads.
	binarySniff = 8 << 10
)

// fileStyle is the chroma style of the syntax colors. It is dark, as
// the terminal theme.
var fileStyle = styles.Get("github-dark")

// cleanPath checks a path that a client sends: relative, with no "..".
func cleanPath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	c := path.Clean(p)
	if c != p || strings.HasPrefix(c, "../") || c == ".." || strings.Contains(p, "\x00") {
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("bad path"))
	}
	return c, nil
}

// readFile returns the content of file p of ref, up to max bytes, and
// its size.
func (s *Server) readFile(ctx context.Context, ref *hubv1.CheckoutRef, p string, max int64) ([]byte, int64, error) {
	refs, err := s.snapshotAndFetch(ctx, ref)
	if err != nil {
		return nil, 0, err
	}
	// ls-tree needs only the trees, which the mirror has. It does not
	// fetch the blob.
	out, err := s.runGit(ctx, refs.mirror, nil, []string{"GIT_NO_LAZY_FETCH=1"}, "ls-tree", "-z", refs.snapshot, "--", p)
	if err == nil {
		meta, _, _ := strings.Cut(strings.TrimRight(out, "\x00"), "\t")
		f := strings.Fields(meta)
		if len(f) == 3 && f[1] == "blob" && shaPattern.MatchString(f[2]) {
			var size int64
			if sz, err := s.runGit(ctx, refs.mirror, nil, nil, "cat-file", "-s", f[2]); err == nil {
				size, _ = strconv.ParseInt(strings.TrimSpace(sz), 10, 64)
			}
			if size > max {
				return nil, size, nil
			}
			b, err := s.runGitBytes(ctx, refs.mirror, nil, nil, "cat-file", "blob", f[2])
			if err != nil {
				return nil, 0, err
			}
			return b, size, nil
		}
	}
	sref, _ := sandboxRef(ref)
	resp, err := call(ctx, s.sandbox.ReadPath, &sandboxv1.ReadPathRequest{
		Ref:      sref,
		Path:     p,
		MaxBytes: max,
	})
	if err != nil {
		return nil, 0, err
	}
	f := resp.GetFile()
	if f == nil {
		return nil, 0, connect.NewError(connect.CodeInvalidArgument, errors.New("not a file"))
	}
	if f.GetTruncated() {
		return nil, f.GetSize(), nil
	}
	return f.GetContent(), f.GetSize(), nil
}

func (s *Server) GetFile(ctx context.Context, req *connect.Request[hubv1.GetFileRequest]) (*connect.Response[hubv1.GetFileResponse], error) {
	ref := req.Msg.GetRef()
	sref, err := sandboxRef(ref)
	if err != nil {
		return nil, err
	}
	p, err := cleanPath(req.Msg.GetPath())
	if err != nil {
		return nil, err
	}
	view := &hubv1.FileView{
		Ref:  ref,
		Path: visibleText(p),
	}
	// The path on the sandbox, for the copy button of the clients.
	if co, err := s.checkout(ctx, ref); err == nil {
		if info, err := call(ctx, s.sandbox.GetInfo, &sandboxv1.GetInfoRequest{}); err == nil {
			full := co.GetPath()
			if p != "" {
				full += "/" + p
			}
			view.DisplayPath = visibleText(tildePath(full, info.GetHomeDir()))
		}
	}
	// The disk tells whether p is a directory.
	resp, err := call(ctx, s.sandbox.ReadPath, &sandboxv1.ReadPathRequest{
		Ref:      sref,
		Path:     p,
		MaxBytes: 1,
	})
	if err != nil {
		return nil, err
	}
	if d := resp.GetDirectory(); d != nil {
		listing := &hubv1.DirectoryListing{}
		for _, e := range d.GetEntries() {
			listing.Entries = append(listing.Entries, &hubv1.DirectoryEntry{
				Name:  visibleText(e.GetName()),
				IsDir: e.GetIsDir(),
				Size:  e.GetSize(),
			})
		}
		// Directories first, then files, without case, as today.
		sort.SliceStable(listing.Entries, func(i, j int) bool {
			a, b := listing.Entries[i], listing.Entries[j]
			if a.GetIsDir() != b.GetIsDir() {
				return a.GetIsDir()
			}
			return strings.ToLower(a.GetName()) < strings.ToLower(b.GetName())
		})
		view.Content = &hubv1.FileView_Directory{
			Directory: listing,
		}
		return connect.NewResponse(&hubv1.GetFileResponse{
			File: view,
		}), nil
	}
	src, size, err := s.readFile(ctx, ref, p, maxRenderFile)
	if err != nil {
		return nil, err
	}
	switch {
	case src == nil && size > maxRenderFile:
		view.Content = &hubv1.FileView_Placeholder{
			Placeholder: "The file is too large to show here.",
		}
	case isBinary(src):
		view.Content = &hubv1.FileView_Placeholder{
			Placeholder: "binary file",
		}
	case isMarkdown(p) && !req.Msg.GetSource():
		view.Content = &hubv1.FileView_Markdown{
			Markdown: &hubv1.MarkdownFile{
				Source: string(src),
			},
		}
	default:
		view.Content = &hubv1.FileView_Text{
			Text: highlight(p, string(src)),
		}
	}
	return connect.NewResponse(&hubv1.GetFileResponse{
		File: view,
	}), nil
}

func (s *Server) GetRawFile(ctx context.Context, req *connect.Request[hubv1.GetRawFileRequest]) (*connect.Response[hubv1.GetRawFileResponse], error) {
	if _, err := sandboxRef(req.Msg.GetRef()); err != nil {
		return nil, err
	}
	p, err := cleanPath(req.Msg.GetPath())
	if err != nil {
		return nil, err
	}
	src, size, err := s.readFile(ctx, req.Msg.GetRef(), p, maxRawFile)
	if err != nil {
		return nil, err
	}
	if src == nil && size > maxRawFile {
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("the file is larger than 20 MB"))
	}
	return connect.NewResponse(&hubv1.GetRawFileResponse{
		Content:     src,
		ContentType: http.DetectContentType(src),
	}), nil
}

func isBinary(b []byte) bool {
	if len(b) > binarySniff {
		b = b[:binarySniff]
		// Do not cut a rune in two.
		for len(b) > 0 && !utf8.Valid(b) && len(b) > binarySniff-4 {
			b = b[:len(b)-1]
		}
	}
	return strings.ContainsRune(string(b), 0) || !utf8.Valid(b)
}

func isMarkdown(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

// highlight returns the lines of src with the syntax colors of chroma.
func highlight(name, src string) *hubv1.TextFile {
	lexer := lexers.Match(path.Base(name))
	if lexer == nil {
		lexer = lexers.Analyse(src)
	}
	if lexer == nil {
		lexer = lexers.Fallback
	}
	lexer = chroma.Coalesce(lexer)
	out := &hubv1.TextFile{
		Language: lexer.Config().Name,
	}
	line := &hubv1.StyledLine{}
	it, err := lexer.Tokenise(nil, src)
	if err != nil {
		for _, l := range strings.Split(src, "\n") {
			out.Lines = append(out.Lines, &hubv1.StyledLine{
				Runs: visibleRuns(l, nil, nil),
			})
		}
		return out
	}
	for tok := it(); tok != chroma.EOF; tok = it() {
		st := tokenStyle(tok.Type)
		parts := strings.Split(tok.Value, "\n")
		for i, part := range parts {
			if i > 0 {
				out.Lines = append(out.Lines, line)
				line = &hubv1.StyledLine{}
			}
			if part != "" {
				line.Runs = append(line.Runs, visibleRuns(part, st, nil)...)
			}
		}
	}
	if len(line.Runs) > 0 {
		out.Lines = append(out.Lines, line)
	}
	return out
}

func tokenStyle(t chroma.TokenType) *hubv1.Style {
	e := fileStyle.Get(t)
	st := &hubv1.Style{
		Bold:      e.Bold == chroma.Yes,
		Italic:    e.Italic == chroma.Yes,
		Underline: e.Underline == chroma.Yes,
	}
	if e.Colour.IsSet() {
		st.Fg = &hubv1.Color{
			Value: &hubv1.Color_Rgb{
				Rgb: uint32(e.Colour.Red())<<16 | uint32(e.Colour.Green())<<8 | uint32(e.Colour.Blue()),
			},
		}
	}
	return st
}
