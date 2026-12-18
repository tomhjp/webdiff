package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The history, worktree, commit, review, and file RPCs of the sandbox
// service.

func (*sandboxAPI) GetHistory(ctx context.Context, req *connect.Request[sandboxv1.GetHistoryRequest]) (*connect.Response[sandboxv1.GetHistoryResponse], error) {
	id := req.Msg.GetId()
	if !historyIDRE.MatchString(id) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad history id"))
	}
	m, ok := readHistoryMeta(id)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no history entry"))
	}
	ansi, err := readHistoryANSI(id)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	resp := &sandboxv1.GetHistoryResponse{
		Entry: historyEntry(ctx, m),
	}
	if max := req.Msg.GetMaxBytes(); max > 0 && int64(len(ansi)) > max {
		ansi = ansi[int64(len(ansi))-max:]
		if i := bytes.IndexByte(ansi, '\n'); i >= 0 {
			ansi = ansi[i+1:]
		}
		resp.Truncated = true
	}
	resp.Ansi = ansi
	return connect.NewResponse(resp), nil
}

func historyEntry(ctx context.Context, m historyMeta) *sandboxv1.HistoryEntry {
	e := &sandboxv1.HistoryEntry{
		Id:           m.ID,
		Session:      m.Session,
		Branch:       m.Branch,
		Started:      timeProto(m.Started),
		Updated:      timeProto(m.Updated),
		Live:         m.Live,
		Running:      sessionExists(ctx, m.Session),
		HasPiSession: piSessionIDRE.MatchString(m.PiSession),
	}
	if m.Kind != "" {
		e.Ref = protoRef(m.Kind, m.Name)
	}
	if p := filepath.Join(historyRoot, m.ID+".txt"); fileExists(p) {
		e.TextPath = p
	}
	return e
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (*sandboxAPI) SetHistoryLive(ctx context.Context, req *connect.Request[sandboxv1.SetHistoryLiveRequest]) (*connect.Response[sandboxv1.SetHistoryLiveResponse], error) {
	if err := setHistoryLive(req.Msg.GetId(), req.Msg.GetLive()); err != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no history entry"))
	}
	sandboxEvents.publish(&sandboxv1.WatchResponse{
		Event: &sandboxv1.WatchResponse_HistoryChanged{
			HistoryChanged: &sandboxv1.HistoryChanged{},
		},
	})
	return connect.NewResponse(&sandboxv1.SetHistoryLiveResponse{}), nil
}

// callHandler runs an HTTP handler of the agent API with a JSON body,
// and returns its status and body. The worktree RPCs use it, so that the
// RPCs and the agent API share the logic.
func callHandler(ctx context.Context, h http.HandlerFunc, path string, body any) (int, []byte) {
	b, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h(w, r)
	return w.Code, w.Body.Bytes()
}

// handlerError makes the error of an HTTP handler into a Connect error.
func handlerError(status int, body []byte) error {
	msg := strings.TrimSpace(string(body))
	var j struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &j) == nil && j.Error != "" {
		msg = j.Error
	}
	code := connect.CodeInternal
	switch status {
	case http.StatusBadRequest:
		code = connect.CodeInvalidArgument
	case http.StatusNotFound:
		code = connect.CodeNotFound
	case http.StatusConflict:
		code = connect.CodeAlreadyExists
	case http.StatusBadGateway:
		code = connect.CodeUnavailable
	}
	return connect.NewError(code, errors.New(msg))
}

func kindName(ref *sandboxv1.CheckoutRef) string {
	if ref.GetKind() == sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		return "worktrees"
	}
	return "repos"
}

func (*sandboxAPI) CreateWorktree(ctx context.Context, req *connect.Request[sandboxv1.CreateWorktreeRequest]) (*connect.Response[sandboxv1.CreateWorktreeResponse], error) {
	m := req.Msg
	if _, err := resolveProtoRef(m.GetFrom()); err != nil {
		return nil, err
	}
	before := len(managedWorktreePaths())
	status, body := callHandler(ctx, handleWorktreeCreate, "/api/worktrees/create", map[string]any{
		"repo":     m.GetFrom().GetName(),
		"kind":     kindName(m.GetFrom()),
		"branch":   m.GetBranch(),
		"fromMain": m.GetFromMain(),
		"pr":       m.GetPr(),
	})
	if status != http.StatusOK {
		return nil, handlerError(status, body)
	}
	var out struct {
		URL  string `json:"url"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return connect.NewResponse(&sandboxv1.CreateWorktreeResponse{
		Ref:     protoRef("worktrees", worktreeSlug(out.Path)),
		Path:    out.Path,
		Created: len(managedWorktreePaths()) > before,
	}), nil
}

func (*sandboxAPI) RemoveWorktree(ctx context.Context, req *connect.Request[sandboxv1.RemoveWorktreeRequest]) (*connect.Response[sandboxv1.RemoveWorktreeResponse], error) {
	ref := req.Msg.GetRef()
	if ref.GetKind() != sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("only a worktree can be removed"))
	}
	status, body := callHandler(ctx, handleWorktreeRemove, "/api/worktrees/remove", map[string]any{
		"name": ref.GetName(),
	})
	if status != http.StatusNoContent && status != http.StatusOK {
		return nil, handlerError(status, body)
	}
	return connect.NewResponse(&sandboxv1.RemoveWorktreeResponse{}), nil
}

func (*sandboxAPI) RenameWorktree(ctx context.Context, req *connect.Request[sandboxv1.RenameWorktreeRequest]) (*connect.Response[sandboxv1.RenameWorktreeResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	if ref.kind != "worktrees" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("only a worktree can be renamed"))
	}
	old := currentBranch(ref.abs)
	status, body := callHandler(ctx, handleWorktreeRename, "/api/worktrees/rename", map[string]any{
		"name":   ref.name,
		"branch": req.Msg.GetBranch(),
	})
	if status != http.StatusOK {
		return nil, handlerError(status, body)
	}
	var out struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return connect.NewResponse(&sandboxv1.RenameWorktreeResponse{
		Ref:       protoRef("worktrees", worktreeSlug(out.Path)),
		Path:      out.Path,
		OldBranch: old,
	}), nil
}

func (*sandboxAPI) RewordCommit(ctx context.Context, req *connect.Request[sandboxv1.RewordCommitRequest]) (*connect.Response[sandboxv1.RewordCommitResponse], error) {
	m := req.Msg
	ref, err := resolveProtoRef(m.GetRef())
	if err != nil {
		return nil, err
	}
	msg, err := cleanCommitMessage(m.GetMessage())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	commitEditMu.Lock()
	defer commitEditMu.Unlock()
	if head := checkoutHead(ctx, ref.abs); m.GetExpectedHead() == "" || head != m.GetExpectedHead() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("HEAD is %s, not %s; load the diff again", head, m.GetExpectedHead()))
	}
	rewritten, err := rewordCommit(ctx, ref.abs, m.GetSha(), msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewResponse(&sandboxv1.RewordCommitResponse{
		Rewritten: rewritten,
	}), nil
}

func (*sandboxAPI) CommitWorkingTree(ctx context.Context, req *connect.Request[sandboxv1.CommitWorkingTreeRequest]) (*connect.Response[sandboxv1.CommitWorkingTreeResponse], error) {
	m := req.Msg
	ref, err := resolveProtoRef(m.GetRef())
	if err != nil {
		return nil, err
	}
	msg, err := cleanCommitMessage(m.GetMessage())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	commitEditMu.Lock()
	defer commitEditMu.Unlock()
	// The same working tree and HEAD give the same snapshot, so the
	// working tree is still what the user saw if the SHA is the same.
	snap, err := snapshotCheckout(ctx, ref)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	if m.GetExpectedSnapshot() == "" || snap.Snapshot != m.GetExpectedSnapshot() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errWorkingTreeChanged)
	}
	// Commit what the diff showed: the files of the snapshot, and not
	// the files that were too large for it.
	sha, err := commitSnapshotTree(ctx, ref.abs, snap, msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&sandboxv1.CommitWorkingTreeResponse{
		Sha: sha,
	}), nil
}

// errWorkingTreeChanged is the error of a commit of a working tree that
// is not the snapshot that the user saw.
var errWorkingTreeChanged = errors.New("the working tree changed; load the diff again")

// commitSnapshotTree commits the working tree of the checkout at dir with
// the message msg, if its tree is the tree of snap. An agent can change
// the files after snapshotCheckout, so the commit is made from a
// private copy of the index: git add, then a check of the tree, then git
// commit with that index. If the tree is not the tree of snap, nothing
// changes. After the commit, the real index is reset to the new HEAD.
// Files that changed after the snapshot stay as changes that are not
// committed.
func commitSnapshotTree(ctx context.Context, dir string, snap checkoutSnapshot, msg string) (string, error) {
	realIndex, err := gitRun(ctx, dir, "", nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "webdiff-commit-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	env := []string{"GIT_INDEX_FILE=" + index}
	if err := copyFile(realIndex, index); errors.Is(err, os.ErrNotExist) {
		if _, err := gitRun(ctx, dir, "", env, "read-tree", "HEAD"); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	specs := []string{":(top)"}
	for _, f := range snap.Omitted {
		specs = append(specs, ":(top,exclude,literal)"+f.Path)
	}
	if _, err := gitRun(ctx, dir, strings.Join(specs, "\x00"), env, "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", connect.NewError(connect.CodeFailedPrecondition, err)
	}
	tree, err := gitRun(ctx, dir, "", env, "write-tree")
	if err != nil {
		return "", err
	}
	if tree != snap.Tree {
		return "", connect.NewError(connect.CodeFailedPrecondition, errWorkingTreeChanged)
	}
	if _, err := gitRun(ctx, dir, msg, env, "commit", "-q", "-s", "-F", "-"); err != nil {
		return "", connect.NewError(connect.CodeFailedPrecondition, err)
	}
	sha, err := gitRun(ctx, dir, "", nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := gitRun(ctx, dir, "", nil, "reset", "-q"); err != nil {
		return "", fmt.Errorf("commit %s is made, but the index was not reset: %w", sha, err)
	}
	return sha, nil
}

func (*sandboxAPI) ListAgentComments(ctx context.Context, req *connect.Request[sandboxv1.ListAgentCommentsRequest]) (*connect.Response[sandboxv1.ListAgentCommentsResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	reviewMu.Lock()
	cs, err := loadReview(ref)
	reviewMu.Unlock()
	if err != nil {
		return nil, err
	}
	resp := &sandboxv1.ListAgentCommentsResponse{
		HeadSha: checkoutHead(ctx, ref.abs),
	}
	for _, c := range cs {
		resp.Comments = append(resp.Comments, &sandboxv1.AgentComment{
			Id:      c.ID,
			File:    c.File,
			OldLine: c.OldLine,
			NewLine: c.NewLine,
			Text:    c.Text,
			Author:  c.Author,
			HeadSha: c.Head,
			Created: timestamppb.New(c.Created),
		})
	}
	return connect.NewResponse(resp), nil
}

func (*sandboxAPI) DeleteAgentComments(ctx context.Context, req *connect.Request[sandboxv1.DeleteAgentCommentsRequest]) (*connect.Response[sandboxv1.DeleteAgentCommentsResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	reviewMu.Lock()
	defer reviewMu.Unlock()
	cs, err := loadReview(ref)
	if err != nil {
		return nil, err
	}
	keep := slices.DeleteFunc(slices.Clone(cs), func(c reviewComment) bool {
		return slices.Contains(req.Msg.GetIds(), c.ID) || (req.Msg.GetAll() && c.Author != "")
	})
	if err := saveReview(ref, keep); err != nil {
		return nil, err
	}
	if len(keep) != len(cs) {
		go notifyAgentComments(ref)
	}
	return connect.NewResponse(&sandboxv1.DeleteAgentCommentsResponse{
		Deleted: int32(len(cs) - len(keep)),
	}), nil
}

func (*sandboxAPI) ReadPath(ctx context.Context, req *connect.Request[sandboxv1.ReadPathRequest]) (*connect.Response[sandboxv1.ReadPathResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	sub := strings.Trim(req.Msg.GetPath(), "/")
	abs := filepath.Join(ref.abs, filepath.FromSlash(sub))
	if !isUnder(abs, ref.abs) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("the path is outside the checkout"))
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || !isUnder(resolved, ref.abs) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such file"))
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such file"))
	}
	if info.IsDir() {
		entries, err := os.ReadDir(resolved)
		if err != nil {
			return nil, err
		}
		dir := &sandboxv1.Directory{}
		for _, e := range entries {
			de := &sandboxv1.DirEntry{
				Name:  e.Name(),
				IsDir: e.IsDir(),
			}
			if fi, err := e.Info(); err == nil && !e.IsDir() {
				de.Size = fi.Size()
			}
			dir.Entries = append(dir.Entries, de)
		}
		return connect.NewResponse(&sandboxv1.ReadPathResponse{
			Result: &sandboxv1.ReadPathResponse_Directory{
				Directory: dir,
			},
		}), nil
	}
	if !info.Mode().IsRegular() {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("not a regular file"))
	}
	max := req.Msg.GetMaxBytes()
	if max <= 0 || max > 32<<20 {
		max = 32 << 20
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, min(info.Size(), max))
	n, _ := f.Read(buf)
	for int64(n) < int64(len(buf)) {
		m, err := f.Read(buf[n:])
		if m == 0 || err != nil {
			break
		}
		n += m
	}
	return connect.NewResponse(&sandboxv1.ReadPathResponse{
		Result: &sandboxv1.ReadPathResponse_File{
			File: &sandboxv1.File{
				Size:      info.Size(),
				Content:   buf[:n],
				Truncated: info.Size() > int64(n),
			},
		},
	}), nil
}

// isUnder reports whether p sits inside (or equals) base, after both
// have been cleaned. ReadPath uses it as a traversal guard:
// each path that wdd names must resolve under ref.abs.
func isUnder(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
