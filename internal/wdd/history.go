package wdd

import (
	"context"
	"errors"
	"log"
	"regexp"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
)

// historyIDPattern is the pattern of the ids of the archives.
var historyIDPattern = regexp.MustCompile(`^[0-9]{1,20}-[A-Za-z0-9._-]{1,200}$`)

// maxHistoryBytes is the most scrollback of an archive that wdd
// renders.
const maxHistoryBytes = 16 << 20

func historyRow(e *sandboxv1.HistoryEntry) *hubv1.HistoryRow {
	row := &hubv1.HistoryRow{
		Id:      e.GetId(),
		Session: visibleText(e.GetSession()),
		Branch:  visibleText(e.GetBranch()),
		Started: e.GetStarted(),
		Updated: e.GetUpdated(),
		Live:    e.GetLive(),
		Running: e.GetRunning(),
	}
	if ref, ok := hubRef(e.GetRef()); ok {
		row.Ref = ref
	}
	return row
}

func (s *Server) ListHistory(ctx context.Context, req *connect.Request[hubv1.ListHistoryRequest]) (*connect.Response[hubv1.ListHistoryResponse], error) {
	sreq := &sandboxv1.ListHistoryRequest{}
	if r := req.Msg.GetRef(); r != nil {
		sref, err := sandboxRef(r)
		if err != nil {
			return nil, err
		}
		sreq.Ref = sref
	}
	list, err := call(ctx, s.sandbox.ListHistory, sreq)
	if err != nil {
		return nil, err
	}
	resp := &hubv1.ListHistoryResponse{}
	for _, e := range list.GetEntries() {
		if !historyIDPattern.MatchString(e.GetId()) {
			continue
		}
		resp.Entries = append(resp.Entries, historyRow(e))
	}
	return connect.NewResponse(resp), nil
}

func (s *Server) GetHistory(ctx context.Context, req *connect.Request[hubv1.GetHistoryRequest]) (*connect.Response[hubv1.GetHistoryResponse], error) {
	id := req.Msg.GetId()
	if !historyIDPattern.MatchString(id) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad history id"))
	}
	h, err := call(ctx, s.sandbox.GetHistory, &sandboxv1.GetHistoryRequest{
		Id:       id,
		MaxBytes: maxHistoryBytes,
	})
	if err != nil {
		return nil, err
	}
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return nil, err
	}
	e := h.GetEntry()
	rows := renderRows(h.GetAnsi(), fileLinks(list.GetCheckouts()))
	resp := &hubv1.GetHistoryResponse{
		Entry:     historyRow(e),
		Lines:     rows,
		Truncated: h.GetTruncated(),
		TextPath:  visibleText(e.GetTextPath()),
		N:         sessionNumber(e.GetSession()),
	}
	// Resume and forget only for an archive that still counts as a
	// stopped session, as the history page of today.
	if e.GetLive() && !e.GetRunning() {
		resp.CanForget = true
		if ref, ok := hubRef(e.GetRef()); ok {
			exists := false
			for _, c := range list.GetCheckouts() {
				if r, ok := hubRef(c.GetRef()); ok && r.GetKind() == ref.GetKind() && r.GetName() == ref.GetName() && !c.GetBroken() {
					exists = true
				}
			}
			switch {
			case exists && e.GetHasPiSession():
				resp.Resume = hubv1.ResumeMode_RESUME_MODE_PI_SESSION
			case exists:
				resp.Resume = hubv1.ResumeMode_RESUME_MODE_NEW_SESSION
			}
		}
	}
	return connect.NewResponse(resp), nil
}

func (s *Server) ForgetHistory(ctx context.Context, req *connect.Request[hubv1.ForgetHistoryRequest]) (*connect.Response[hubv1.ForgetHistoryResponse], error) {
	if !historyIDPattern.MatchString(req.Msg.GetId()) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad history id"))
	}
	if _, err := call(ctx, s.sandbox.SetHistoryLive, &sandboxv1.SetHistoryLiveRequest{
		Id:   req.Msg.GetId(),
		Live: false,
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.ForgetHistoryResponse{}), nil
}

func (s *Server) CreateWorktree(ctx context.Context, req *connect.Request[hubv1.CreateWorktreeRequest]) (*connect.Response[hubv1.CreateWorktreeResponse], error) {
	from, err := sandboxRef(req.Msg.GetFrom())
	if err != nil {
		return nil, err
	}
	if req.Msg.GetPr() < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad pull request number"))
	}
	// A fetch from the remote can take some time.
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	resp, err := s.sandbox.CreateWorktree(ctx, connect.NewRequest(&sandboxv1.CreateWorktreeRequest{
		From:     from,
		Branch:   req.Msg.GetBranch(),
		FromMain: req.Msg.GetFromMain(),
		Pr:       req.Msg.GetPr(),
	}))
	if err != nil {
		return nil, sandboxError(err)
	}
	ref, ok := hubRef(resp.Msg.GetRef())
	if !ok {
		return nil, connect.NewError(connect.CodeDataLoss, errors.New("sandbox: bad worktree name"))
	}
	return connect.NewResponse(&hubv1.CreateWorktreeResponse{
		Ref:     ref,
		Path:    visibleText(resp.Msg.GetPath()),
		Created: resp.Msg.GetCreated(),
	}), nil
}

func (s *Server) RemoveWorktree(ctx context.Context, req *connect.Request[hubv1.RemoveWorktreeRequest]) (*connect.Response[hubv1.RemoveWorktreeResponse], error) {
	ref, err := sandboxRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	if _, err := call(ctx, s.sandbox.RemoveWorktree, &sandboxv1.RemoveWorktreeRequest{
		Ref: ref,
	}); err != nil {
		return nil, err
	}
	// The state of the user about the worktree goes with it.
	key := refKey(req.Msg.GetRef())
	_ = s.state.update(func(d *stateData) {
		delete(d.Selections, key)
		delete(d.Drafts, key)
	})
	return connect.NewResponse(&hubv1.RemoveWorktreeResponse{}), nil
}

func (s *Server) RenameWorktree(ctx context.Context, req *connect.Request[hubv1.RenameWorktreeRequest]) (*connect.Response[hubv1.RenameWorktreeResponse], error) {
	ref, err := sandboxRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	// The issues of the branch go to the new branch.
	var oldBranch string
	if co, err := s.checkout(ctx, req.Msg.GetRef()); err == nil {
		oldBranch = co.GetBranch()
	}
	resp, err := call(ctx, s.sandbox.RenameWorktree, &sandboxv1.RenameWorktreeRequest{
		Ref:    ref,
		Branch: req.Msg.GetBranch(),
	})
	if err != nil {
		return nil, err
	}
	nref, ok := hubRef(resp.GetRef())
	if !ok {
		return nil, connect.NewError(connect.CodeDataLoss, errors.New("sandbox: bad worktree name"))
	}
	if oldBranch != "" && oldBranch != req.Msg.GetBranch() {
		if err := s.issues.Rename(oldBranch, req.Msg.GetBranch()); err != nil {
			log.Printf("move the issues of branch %q: %v", oldBranch, err)
		}
	}
	// The state of the user moves to the new name.
	oldKey, newKey := refKey(req.Msg.GetRef()), refKey(nref)
	_ = s.state.update(func(d *stateData) {
		if v, ok := d.Selections[oldKey]; ok {
			delete(d.Selections, oldKey)
			d.Selections[newKey] = v
		}
		if v, ok := d.Drafts[oldKey]; ok {
			delete(d.Drafts, oldKey)
			d.Drafts[newKey] = v
		}
	})
	return connect.NewResponse(&hubv1.RenameWorktreeResponse{
		Ref:  nref,
		Path: visibleText(resp.GetPath()),
	}), nil
}

func (s *Server) RewordCommit(ctx context.Context, req *connect.Request[hubv1.RewordCommitRequest]) (*connect.Response[hubv1.RewordCommitResponse], error) {
	ref, err := sandboxRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	if !shaPattern.MatchString(req.Msg.GetSha()) || !shaPattern.MatchString(req.Msg.GetExpectedHead()) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad SHA"))
	}
	resp, err := call(ctx, s.sandbox.RewordCommit, &sandboxv1.RewordCommitRequest{
		Ref:          ref,
		Sha:          req.Msg.GetSha(),
		Message:      req.Msg.GetMessage(),
		ExpectedHead: req.Msg.GetExpectedHead(),
	})
	if err != nil {
		return nil, err
	}
	rewritten := map[string]string{}
	for k, v := range resp.GetRewritten() {
		if shaPattern.MatchString(k) && shaPattern.MatchString(v) {
			rewritten[k] = v
		}
	}
	// The saved selection names the new commits, as app.js does today.
	key := refKey(req.Msg.GetRef())
	_ = s.state.update(func(d *stateData) {
		for i, id := range d.Selections[key] {
			if n, ok := rewritten[id]; ok {
				d.Selections[key][i] = n
			}
		}
	})
	return connect.NewResponse(&hubv1.RewordCommitResponse{
		Rewritten: rewritten,
	}), nil
}

func (s *Server) CommitWorkingTree(ctx context.Context, req *connect.Request[hubv1.CommitWorkingTreeRequest]) (*connect.Response[hubv1.CommitWorkingTreeResponse], error) {
	ref, err := sandboxRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	if !shaPattern.MatchString(req.Msg.GetExpectedSnapshot()) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad snapshot"))
	}
	resp, err := call(ctx, s.sandbox.CommitWorkingTree, &sandboxv1.CommitWorkingTreeRequest{
		Ref:              ref,
		Message:          req.Msg.GetMessage(),
		ExpectedSnapshot: req.Msg.GetExpectedSnapshot(),
	})
	if err != nil {
		return nil, err
	}
	if !shaPattern.MatchString(resp.GetSha()) {
		return nil, connect.NewError(connect.CodeDataLoss, errors.New("sandbox: bad SHA"))
	}
	return connect.NewResponse(&hubv1.CommitWorkingTreeResponse{
		Sha: resp.GetSha(),
	}), nil
}
