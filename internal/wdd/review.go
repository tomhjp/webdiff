package wdd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The drafts of the user are on wdd (docs/split/README.md, F6). The
// comments of agents are on the sandbox. A client sends both to an agent
// with SendComments, and aix review sends them to GitHub.

// draft is a review comment of the user.
type draft struct {
	ID      string    `json:"id"`
	File    string    `json:"file"`
	OldLine string    `json:"oldLine"`
	NewLine string    `json:"newLine"`
	Text    string    `json:"text"`
	Head    string    `json:"head"`
	Created time.Time `json:"created"`
}

const (
	maxCommentText = 20000
	maxComments    = 500
)

var lineRangePattern = regexp.MustCompile(`^[1-9][0-9]{0,8}(-[1-9][0-9]{0,8})?$`)

func newID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// commentTarget finds the checkout of a request: ref, or the checkout
// that has the directory path (aix review knows only the directory).
func (s *Server) commentTarget(ctx context.Context, ref *hubv1.CheckoutRef, path string) (*hubv1.CheckoutRef, *sandboxv1.Checkout, error) {
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return nil, nil, err
	}
	var best *sandboxv1.Checkout
	for _, c := range list.GetCheckouts() {
		r, ok := hubRef(c.GetRef())
		if !ok {
			continue
		}
		switch {
		case ref != nil:
			if r.GetKind() == ref.GetKind() && r.GetName() == ref.GetName() {
				best = c
			}
		case path != "":
			cp := c.GetPath()
			if (path == cp || strings.HasPrefix(path, cp+"/")) && (best == nil || len(cp) > len(best.GetPath())) {
				best = c
			}
		}
	}
	if best == nil {
		return nil, nil, connect.NewError(connect.CodeNotFound, errors.New("no such checkout"))
	}
	r, _ := hubRef(best.GetRef())
	return r, best, nil
}

// unknownAuthor is the author of a comment on the sandbox that has no
// author, after the drafts from before the split moved (see
// moveLegacyDrafts).
const unknownAuthor = "unknown"

// moveLegacyDrafts moves the drafts of the user from before the split
// (comments on the sandbox with no author) to wdd, one time for all
// checkouts (D14). After that, wdd never makes a comment of the sandbox
// a draft of the user: anything on the sandbox can write a comment with
// no author, and the clients and aix review must not show it as the
// text of the user.
func (s *Server) moveLegacyDrafts(ctx context.Context) error {
	s.legacyMu.Lock()
	defer s.legacyMu.Unlock()
	var done bool
	s.state.read(func(st *stateData) {
		done = st.LegacyDraftsMoved
	})
	if done {
		return nil
	}
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return err
	}
	for _, c := range list.GetCheckouts() {
		ref, ok := hubRef(c.GetRef())
		if !ok {
			continue
		}
		if err := s.moveLegacyDraftsOf(ctx, ref); err != nil {
			// The drafts of this checkout stay on the sandbox, and
			// show as comments of an unknown author. They are not
			// lost.
			log.Printf("move the drafts of %s from the sandbox: %v", refKey(ref), err)
		}
	}
	return s.state.update(func(st *stateData) {
		st.LegacyDraftsMoved = true
	})
}

// moveLegacyDraftsOf moves the drafts of ref from the sandbox to wdd.
func (s *Server) moveLegacyDraftsOf(ctx context.Context, ref *hubv1.CheckoutRef) error {
	sref, err := sandboxRef(ref)
	if err != nil {
		return err
	}
	agent, err := call(ctx, s.sandbox.ListAgentComments, &sandboxv1.ListAgentCommentsRequest{
		Ref: sref,
	})
	if err != nil {
		return err
	}
	key := refKey(ref)
	var legacy []draft
	for _, c := range agent.GetComments() {
		if c.GetAuthor() != "" {
			continue
		}
		legacy = append(legacy, draft{
			ID:      c.GetId(),
			File:    c.GetFile(),
			OldLine: c.GetOldLine(),
			NewLine: c.GetNewLine(),
			Text:    c.GetText(),
			Head:    c.GetHeadSha(),
			Created: c.GetCreated().AsTime(),
		})
	}
	if len(legacy) == 0 {
		return nil
	}
	var ids []string
	if err := s.state.update(func(st *stateData) {
		if st.Drafts == nil {
			st.Drafts = map[string][]draft{}
		}
		for _, d := range legacy {
			ids = append(ids, d.ID)
			if !slices.ContainsFunc(st.Drafts[key], func(x draft) bool { return x.ID == d.ID }) {
				st.Drafts[key] = append(st.Drafts[key], d)
			}
		}
	}); err != nil {
		return err
	}
	_, err = call(ctx, s.sandbox.DeleteAgentComments, &sandboxv1.DeleteAgentCommentsRequest{
		Ref: sref,
		Ids: ids,
	})
	return err
}

// comments returns the drafts and the agent comments of ref, and HEAD.
func (s *Server) comments(ctx context.Context, ref *hubv1.CheckoutRef) ([]*hubv1.ReviewComment, string, error) {
	sref, err := sandboxRef(ref)
	if err != nil {
		return nil, "", err
	}
	if err := s.moveLegacyDrafts(ctx); err != nil {
		return nil, "", err
	}
	agent, err := call(ctx, s.sandbox.ListAgentComments, &sandboxv1.ListAgentCommentsRequest{
		Ref: sref,
	})
	if err != nil {
		return nil, "", err
	}
	head := agent.GetHeadSha()
	var out []*hubv1.ReviewComment
	for _, c := range agent.GetComments() {
		author := visibleText(c.GetAuthor())
		if author == "" {
			author = unknownAuthor
		}
		out = append(out, &hubv1.ReviewComment{
			Id:       c.GetId(),
			Source:   hubv1.CommentSource_COMMENT_SOURCE_AGENT,
			File:     visibleText(c.GetFile()),
			OldLine:  c.GetOldLine(),
			NewLine:  c.GetNewLine(),
			Text:     c.GetText(),
			Author:   author,
			HeadSha:  c.GetHeadSha(),
			Created:  c.GetCreated(),
			Outdated: c.GetHeadSha() != head,
		})
	}
	s.state.read(func(st *stateData) {
		for _, d := range st.Drafts[refKey(ref)] {
			out = append(out, draftProto(d, head))
		}
	})
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].GetCreated().AsTime().Before(out[j].GetCreated().AsTime())
	})
	return out, head, nil
}

func draftProto(d draft, head string) *hubv1.ReviewComment {
	return &hubv1.ReviewComment{
		Id:       d.ID,
		Source:   hubv1.CommentSource_COMMENT_SOURCE_USER,
		File:     visibleText(d.File),
		OldLine:  d.OldLine,
		NewLine:  d.NewLine,
		Text:     d.Text,
		HeadSha:  d.Head,
		Created:  timestamppb.New(d.Created),
		Outdated: d.Head != head,
	}
}

func (s *Server) ListComments(ctx context.Context, req *connect.Request[hubv1.ListCommentsRequest]) (*connect.Response[hubv1.ListCommentsResponse], error) {
	ref, _, err := s.commentTarget(ctx, req.Msg.GetRef(), req.Msg.GetPath())
	if err != nil {
		return nil, err
	}
	cs, head, err := s.comments(ctx, ref)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.ListCommentsResponse{
		Ref:      ref,
		HeadSha:  head,
		Comments: cs,
	}), nil
}

func (s *Server) SaveComment(ctx context.Context, req *connect.Request[hubv1.SaveCommentRequest]) (*connect.Response[hubv1.SaveCommentResponse], error) {
	m := req.Msg
	ref, _, err := s.commentTarget(ctx, m.GetRef(), "")
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(m.GetText())
	if text == "" || len(text) > maxCommentText {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("the text must have 1 to %d bytes", maxCommentText))
	}
	for _, l := range []string{m.GetOldLine(), m.GetNewLine()} {
		if l != "" && !lineRangePattern.MatchString(l) {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("line %q is not \"n\" or \"a-b\"", l))
		}
	}
	cs, head, err := s.comments(ctx, ref)
	if err != nil {
		return nil, err
	}
	key := refKey(ref)
	d := draft{
		ID:      newID(),
		File:    m.GetFile(),
		OldLine: m.GetOldLine(),
		NewLine: m.GetNewLine(),
		Text:    text,
		Head:    m.GetHeadSha(),
		Created: time.Now().UTC(),
	}
	if d.Head == "" {
		d.Head = head
	}
	if id := m.GetId(); id != "" {
		i := slices.IndexFunc(cs, func(c *hubv1.ReviewComment) bool { return c.GetId() == id })
		if i < 0 {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("no such comment"))
		}
		old := cs[i]
		// A change keeps the location. A change of an agent comment
		// makes it a draft of the user.
		d.File, d.OldLine, d.NewLine, d.Head, d.Created = old.GetFile(), old.GetOldLine(), old.GetNewLine(), old.GetHeadSha(), old.GetCreated().AsTime()
		if old.GetSource() == hubv1.CommentSource_COMMENT_SOURCE_AGENT {
			sref, _ := sandboxRef(ref)
			if _, err := call(ctx, s.sandbox.DeleteAgentComments, &sandboxv1.DeleteAgentCommentsRequest{
				Ref: sref,
				Ids: []string{id},
			}); err != nil {
				return nil, err
			}
		} else {
			d.ID = id
		}
	} else if len(cs) >= maxComments {
		return nil, connect.NewError(connect.CodeResourceExhausted, fmt.Errorf("a checkout can have at most %d comments", maxComments))
	}
	if err := s.state.update(func(st *stateData) {
		if st.Drafts == nil {
			st.Drafts = map[string][]draft{}
		}
		list := slices.DeleteFunc(st.Drafts[key], func(x draft) bool { return x.ID == d.ID })
		st.Drafts[key] = append(list, d)
	}); err != nil {
		return nil, err
	}
	s.events.publish(commentsChanged(ref))
	return connect.NewResponse(&hubv1.SaveCommentResponse{
		Comment: draftProto(d, head),
	}), nil
}

func commentsChanged(ref *hubv1.CheckoutRef) *hubv1.WatchResponse {
	return &hubv1.WatchResponse{
		Event: &hubv1.WatchResponse_CommentsChanged{
			CommentsChanged: &hubv1.CommentsChanged{
				Ref: ref,
			},
		},
	}
}

// deleteComments deletes the drafts and agent comments ids of ref, and
// returns how many it deleted.
func (s *Server) deleteComments(ctx context.Context, ref *hubv1.CheckoutRef, ids []string) (int32, error) {
	key := refKey(ref)
	var deleted int32
	var rest []string
	if err := s.state.update(func(st *stateData) {
		for _, id := range ids {
			before := len(st.Drafts[key])
			st.Drafts[key] = slices.DeleteFunc(st.Drafts[key], func(x draft) bool { return x.ID == id })
			if len(st.Drafts[key]) < before {
				deleted++
			} else {
				rest = append(rest, id)
			}
		}
		if len(st.Drafts[key]) == 0 {
			delete(st.Drafts, key)
		}
	}); err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		sref, _ := sandboxRef(ref)
		resp, err := call(ctx, s.sandbox.DeleteAgentComments, &sandboxv1.DeleteAgentCommentsRequest{
			Ref: sref,
			Ids: rest,
		})
		if err != nil {
			return deleted, err
		}
		deleted += resp.GetDeleted()
	}
	s.events.publish(commentsChanged(ref))
	return deleted, nil
}

func (s *Server) DeleteComments(ctx context.Context, req *connect.Request[hubv1.DeleteCommentsRequest]) (*connect.Response[hubv1.DeleteCommentsResponse], error) {
	ref, _, err := s.commentTarget(ctx, req.Msg.GetRef(), req.Msg.GetPath())
	if err != nil {
		return nil, err
	}
	n, err := s.deleteComments(ctx, ref, req.Msg.GetIds())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.DeleteCommentsResponse{
		Deleted: n,
	}), nil
}

func (s *Server) SendComments(ctx context.Context, req *connect.Request[hubv1.SendCommentsRequest]) (*connect.Response[hubv1.SendCommentsResponse], error) {
	ref, co, err := s.commentTarget(ctx, req.Msg.GetRef(), "")
	if err != nil {
		return nil, err
	}
	cs, _, err := s.comments(ctx, ref)
	if err != nil {
		return nil, err
	}
	var send []*hubv1.ReviewComment
	for _, c := range cs {
		if slices.Contains(req.Msg.GetIds(), c.GetId()) {
			send = append(send, c)
		}
	}
	if len(send) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no comments to send"))
	}
	sref, _ := sandboxRef(ref)
	ctx2, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := s.sandbox.SendToCheckout(ctx2, connect.NewRequest(&sandboxv1.SendToCheckoutRequest{
		Ref:  sref,
		N:    req.Msg.GetN(),
		Text: formatPrompt(co.GetPath(), send),
	}))
	if err != nil {
		return nil, sandboxError(err)
	}
	var ids []string
	for _, c := range send {
		ids = append(ids, c.GetId())
	}
	if _, err := s.deleteComments(ctx, ref, ids); err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.SendCommentsResponse{
		Sent:   int32(len(send)),
		PaneId: resp.Msg.GetPaneId(),
	}), nil
}

// formatPrompt makes the prompt of the comments, as the web UI does
// today (formatPrompt in claude.go).
func formatPrompt(repo string, comments []*hubv1.ReviewComment) string {
	var b strings.Builder
	if repo != "" {
		fmt.Fprintf(&b, "Review comments from webdiff for %s.\n\n", repo)
	} else {
		b.WriteString("Review comments from webdiff.\n\n")
	}
	for _, c := range comments {
		var loc string
		switch {
		case c.GetFile() == "":
			loc = "(overall review)"
		case c.GetNewLine() != "":
			loc = fmt.Sprintf("%s:%s", c.GetFile(), c.GetNewLine())
		case c.GetOldLine() != "":
			loc = fmt.Sprintf("%s (removed line %s)", c.GetFile(), c.GetOldLine())
		default:
			loc = fmt.Sprintf("%s (whole file)", c.GetFile())
		}
		text := strings.TrimSpace(c.GetText())
		if text == "" {
			continue
		}
		text = strings.ReplaceAll(text, "\n", "\n  ")
		if c.GetAuthor() != "" {
			loc += " (from " + c.GetAuthor() + ")"
		}
		fmt.Fprintf(&b, "- %s — %s\n", loc, text)
	}
	return strings.TrimRight(b.String(), "\n")
}
