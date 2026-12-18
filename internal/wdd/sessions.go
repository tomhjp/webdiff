package wdd

import (
	"context"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	terminal "github.com/buildkite/terminal-to-html/v3"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"google.golang.org/protobuf/proto"
)

// paneIDPattern is the pattern of the pane ids, which are Rex blocks
// ("session:<id>/block:<id>").
var paneIDPattern = regexp.MustCompile(`^session:[A-Za-z0-9_-]{1,100}/block:[A-Za-z0-9_-]{1,100}$`)

func checkPane(id string) error {
	if !paneIDPattern.MatchString(id) {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("bad pane id"))
	}
	return nil
}

// maxTerminalLines is the most lines that wdd keeps of a pane.
const maxTerminalLines = 100000

// maxAttachment is the largest attachment.
const maxAttachment = 20 << 20

func (s *Server) GetSession(ctx context.Context, req *connect.Request[hubv1.GetSessionRequest]) (*connect.Response[hubv1.GetSessionResponse], error) {
	info, err := call(ctx, s.sandbox.GetInfo, &sandboxv1.GetInfoRequest{})
	if err != nil {
		return nil, err
	}
	list, err := call(ctx, s.sandbox.ListSessions, &sandboxv1.ListSessionsRequest{})
	if err != nil {
		return nil, err
	}
	v := &hubv1.SessionView{
		Agents:       info.GetAgents(),
		BranchPrefix: visibleText(info.GetBranchPrefix()),
	}
	var ref *hubv1.CheckoutRef
	n := int32(1)
	var pane *sandboxv1.Pane
	switch t := req.Msg.GetTarget().(type) {
	case *hubv1.GetSessionRequest_PaneId:
		if err := checkPane(t.PaneId); err != nil {
			return nil, err
		}
		for _, p := range list.GetPanes() {
			if p.GetId() == t.PaneId {
				pane = p
			}
		}
		if pane == nil {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("the pane does not run"))
		}
		if r, ok := hubRef(pane.GetRef()); ok && pane.GetManaged() {
			ref = r
			n = pane.GetN()
		}
	case *hubv1.GetSessionRequest_Checkout:
		ref = t.Checkout.GetRef()
		if _, err := sandboxRef(ref); err != nil {
			return nil, err
		}
		if t.Checkout.GetN() > 0 {
			n = t.Checkout.GetN()
		}
		for _, p := range list.GetPanes() {
			if r, ok := hubRef(p.GetRef()); ok && p.GetManaged() && p.GetN() == n && r.GetKind() == ref.GetKind() && r.GetName() == ref.GetName() {
				pane = p
			}
		}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no target"))
	}
	v.N = n
	v.Tag = sessionTag(n)
	if pane != nil {
		v.Running = true
		v.PaneId = pane.GetId()
		v.Session = visibleText(pane.GetSession())
		v.Agent = visibleText(pane.GetAgent())
		if v.Agent == "" {
			v.Agent = visibleText(pane.GetCommand())
		}
		v.Managed = pane.GetManaged()
		v.Spinning = pane.GetSpinning()
	}
	if ref != nil {
		co, err := s.checkout(ctx, ref)
		if err != nil {
			return nil, err
		}
		v.Heading = s.heading(ctx, co, info)
		v.Heading.Stats = summary(co.GetAllChanges())
		for _, p := range list.GetPanes() {
			r, ok := hubRef(p.GetRef())
			if !ok || !p.GetManaged() || p.GetN() == n || r.GetKind() != ref.GetKind() || r.GetName() != ref.GetName() {
				continue
			}
			v.OtherSessions = append(v.OtherSessions, liveRow(p))
		}
	}
	return connect.NewResponse(&hubv1.GetSessionResponse{
		Session: v,
	}), nil
}

func (s *Server) StartSession(ctx context.Context, req *connect.Request[hubv1.StartSessionRequest]) (*connect.Response[hubv1.StartSessionResponse], error) {
	sref, err := sandboxRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	// Starting an agent can take some seconds.
	ctx, cancel := context.WithTimeout(ctx, 60*1e9)
	defer cancel()
	resp, err := s.sandbox.StartSession(ctx, connect.NewRequest(&sandboxv1.StartSessionRequest{
		Ref:             sref,
		N:               req.Msg.GetN(),
		NewSession:      req.Msg.GetNewSession(),
		Agent:           req.Msg.GetAgent(),
		ResumeHistoryId: req.Msg.GetResumeHistoryId(),
	}))
	if err != nil {
		return nil, sandboxError(err)
	}
	m := resp.Msg
	if err := checkPane(m.GetPaneId()); err != nil {
		return nil, connect.NewError(connect.CodeDataLoss, errors.New("sandbox: bad pane id"))
	}
	return connect.NewResponse(&hubv1.StartSessionResponse{
		PaneId:  m.GetPaneId(),
		N:       m.GetN(),
		Agent:   visibleText(m.GetAgent()),
		Started: m.GetStarted(),
	}), nil
}

// fileLinks returns a linkFunc that makes file:// links into the
// checkouts file targets, and keeps http and https links. It drops all
// other links (docs/split/README.md, S6).
func fileLinks(checkouts []*sandboxv1.Checkout) linkFunc {
	return func(raw string) *hubv1.Link {
		u, err := url.Parse(raw)
		if err != nil {
			return nil
		}
		switch u.Scheme {
		case "http", "https":
			if u.Host == "" {
				return nil
			}
			return &hubv1.Link{
				Target: &hubv1.Link_Url{
					Url: u.String(),
				},
			}
		case "file":
			p := path.Clean(u.Path)
			// The longest checkout path that has p wins, because the
			// worktrees are in the root dir.
			var best *sandboxv1.Checkout
			for _, c := range checkouts {
				cp := c.GetPath()
				if cp != "" && strings.HasPrefix(p, cp+"/") && (best == nil || len(cp) > len(best.GetPath())) {
					best = c
				}
			}
			ref, ok := hubRef(best.GetRef())
			if best == nil || !ok {
				return nil
			}
			rel := strings.TrimPrefix(p, best.GetPath()+"/")
			line, _ := strconv.Atoi(strings.TrimPrefix(u.Fragment, "L"))
			return &hubv1.Link{
				Target: &hubv1.Link_File{
					File: &hubv1.FileTarget{
						Ref:  ref,
						Path: rel,
						Line: int32(max(line, 0)),
					},
				},
			}
		}
		return nil
	}
}

func (s *Server) StreamTerminal(ctx context.Context, req *connect.Request[hubv1.StreamTerminalRequest], stream *connect.ServerStream[hubv1.StreamTerminalResponse]) error {
	paneID := req.Msg.GetPaneId()
	if err := checkPane(paneID); err != nil {
		return err
	}
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return err
	}
	links := fileLinks(list.GetCheckouts())

	// The heading of the checkout of the pane, when the client wants it.
	var ref *hubv1.CheckoutRef
	if req.Msg.GetWithHeading() {
		if sessions, err := call(ctx, s.sandbox.ListSessions, &sandboxv1.ListSessionsRequest{}); err == nil {
			for _, p := range sessions.GetPanes() {
				if r, ok := hubRef(p.GetRef()); ok && p.GetId() == paneID && p.GetManaged() {
					ref = r
				}
			}
		}
	}
	events, cancelEvents := s.events.subscribe()
	defer func() { cancelEvents() }()
	var lastHeading *hubv1.Heading
	sendHeading := func() error {
		if ref == nil {
			return nil
		}
		info, err := call(ctx, s.sandbox.GetInfo, &sandboxv1.GetInfoRequest{})
		if err != nil {
			return nil
		}
		co, err := s.checkout(ctx, ref)
		if err != nil {
			return nil
		}
		h := s.heading(ctx, co, info)
		h.Stats = summary(co.GetAllChanges())
		if proto.Equal(h, lastHeading) {
			return nil
		}
		lastHeading = h
		return stream.Send(&hubv1.StreamTerminalResponse{
			Update: &hubv1.StreamTerminalResponse_Heading{
				Heading: h,
			},
		})
	}
	if err := sendHeading(); err != nil {
		return err
	}

	ps, err := s.sandbox.StreamPane(ctx, connect.NewRequest(&sandboxv1.StreamPaneRequest{
		PaneId: paneID,
	}))
	if err != nil {
		return sandboxError(err)
	}
	defer ps.Close()
	type update struct {
		msg *sandboxv1.StreamPaneResponse
		err error
	}
	updates := make(chan update)
	go func() {
		defer close(updates)
		for ps.Receive() {
			select {
			case updates <- update{msg: ps.Msg()}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case updates <- update{err: ps.Err()}:
		case <-ctx.Done():
		}
	}()

	// A change of a pull request can change the heading.
	var prChanged <-chan struct{}
	if ref != nil {
		prChanged = s.prs.Changes()
	}
	var lines int // the number of lines that the client has
	var started bool
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-prChanged:
			prChanged = s.prs.Changes()
			if err := sendHeading(); err != nil {
				return err
			}
			continue
		case ev, ok := <-events:
			if !ok {
				// The stream was too slow for the events, and some
				// are lost. Subscribe again, and send the heading,
				// which can have changed.
				events, cancelEvents = s.events.subscribe()
				if err := sendHeading(); err != nil {
					return err
				}
				continue
			}
			if c := ev.GetCheckoutChanged(); c != nil && ref != nil && c.GetRef().GetName() == ref.GetName() && c.GetRef().GetKind() == ref.GetKind() {
				if err := sendHeading(); err != nil {
					return err
				}
			}
			continue
		case u, ok := <-updates:
			if !ok {
				return nil
			}
			if u.err != nil {
				return sandboxError(u.err)
			}
			out, next, err := nextRows(lines, u.msg, links)
			if err != nil {
				return connect.NewError(connect.CodeDataLoss, err)
			}
			if started && !out.GetReset_() && out.GetDrop() == 0 && int(out.GetKeep()) == lines && len(out.GetAppend()) == 0 {
				// A keepalive.
				continue
			}
			if !started {
				out.Reset_ = true
			}
			if err := stream.Send(&hubv1.StreamTerminalResponse{
				Update: &hubv1.StreamTerminalResponse_Rows{
					Rows: out,
				},
			}); err != nil {
				return err
			}
			started = true
			lines = next
		}
	}
}

// nextRows checks a message of StreamPane against n, the number of lines
// that wdd and the client have, and returns the change for the client
// and the new number of lines. The numbers come from the sandbox, so it
// checks them.
//
// Each line of the pane is complete (the vt format of Rex ends the
// styles of each line), so wdd renders each new line alone, and a line
// that the client keeps does not change. Thus the change of the rows is
// the change of the lines, and wdd renders only the new lines, not the
// whole scrollback. A line that breaks the rule shows wrong, but only
// that line.
func nextRows(n int, m *sandboxv1.StreamPaneResponse, links linkFunc) (*hubv1.TerminalRows, int, error) {
	if m.GetReset_() {
		n = 0
	}
	drop, keep := int(m.GetDrop()), int(m.GetKeep())
	add := m.GetAppend()
	if drop < 0 || keep < 0 || drop+keep > n {
		return nil, 0, errors.New("sandbox: bad terminal delta")
	}
	// Keep at most maxTerminalLines: the oldest lines go first.
	if over := keep + len(add) - maxTerminalLines; over > 0 {
		k := min(over, keep)
		drop += k
		keep -= k
		add = add[over-k:]
	}
	rows := make([]*hubv1.StyledLine, len(add))
	for i, l := range add {
		rows[i] = renderLine(l, links)
	}
	return &hubv1.TerminalRows{
		Reset_: m.GetReset_(),
		Drop:   int32(drop),
		Keep:   int32(keep),
		Append: rows,
	}, keep + len(add), nil
}

// renderLine runs the terminal emulator on one raw line of a pane, and
// returns it as one row. A line that the emulator wraps, or that moves
// the cursor down, still gives one row.
func renderLine(raw []byte, links linkFunc) *hubv1.StyledLine {
	screen, _ := terminal.NewScreen()
	screen.Write(raw)
	out := &hubv1.StyledLine{}
	for _, l := range screen.StyledLines() {
		out.Runs = append(out.Runs, protoLine(l, links).GetRuns()...)
	}
	return out
}

// renderRows runs the terminal emulator on raw, which can have many
// lines, and returns the rows. The history view uses it for an archive.
func renderRows(raw []byte, links linkFunc) []*hubv1.StyledLine {
	screen, _ := terminal.NewScreen()
	screen.Write(raw)
	lines := screen.StyledLines()
	rows := make([]*hubv1.StyledLine, len(lines))
	for i, l := range lines {
		rows[i] = protoLine(l, links)
	}
	return rows
}

var hubKeys = map[hubv1.Key]sandboxv1.Key{
	hubv1.Key_KEY_LEFT:   sandboxv1.Key_KEY_LEFT,
	hubv1.Key_KEY_UP:     sandboxv1.Key_KEY_UP,
	hubv1.Key_KEY_DOWN:   sandboxv1.Key_KEY_DOWN,
	hubv1.Key_KEY_RIGHT:  sandboxv1.Key_KEY_RIGHT,
	hubv1.Key_KEY_ESCAPE: sandboxv1.Key_KEY_ESCAPE,
	hubv1.Key_KEY_ENTER:  sandboxv1.Key_KEY_ENTER,
	hubv1.Key_KEY_CTRL_T: sandboxv1.Key_KEY_CTRL_T,
}

func (s *Server) SendKey(ctx context.Context, req *connect.Request[hubv1.SendKeyRequest]) (*connect.Response[hubv1.SendKeyResponse], error) {
	if err := checkPane(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	key, ok := hubKeys[req.Msg.GetKey()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unsupported key"))
	}
	if _, err := call(ctx, s.sandbox.SendKey, &sandboxv1.SendKeyRequest{
		PaneId: req.Msg.GetPaneId(),
		Key:    key,
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.SendKeyResponse{}), nil
}

func (s *Server) SendText(ctx context.Context, req *connect.Request[hubv1.SendTextRequest]) (*connect.Response[hubv1.SendTextResponse], error) {
	if err := checkPane(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	if _, err := call(ctx, s.sandbox.SendText, &sandboxv1.SendTextRequest{
		PaneId: req.Msg.GetPaneId(),
		Text:   req.Msg.GetText(),
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.SendTextResponse{}), nil
}

func (s *Server) ResizeTerminal(ctx context.Context, req *connect.Request[hubv1.ResizeTerminalRequest]) (*connect.Response[hubv1.ResizeTerminalResponse], error) {
	m := req.Msg
	if err := checkPane(m.GetPaneId()); err != nil {
		return nil, err
	}
	resp, err := call(ctx, s.sandbox.ResizePane, &sandboxv1.ResizePaneRequest{
		PaneId:       m.GetPaneId(),
		Columns:      m.GetColumns(),
		Rows:         m.GetRows(),
		CellWidthPx:  m.GetCellWidthPx(),
		CellHeightPx: m.GetCellHeightPx(),
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.ResizeTerminalResponse{
		Resized: resp.GetResized(),
		Columns: resp.GetColumns(),
		Rows:    resp.GetRows(),
	}), nil
}

func (s *Server) AttachFile(ctx context.Context, req *connect.Request[hubv1.AttachFileRequest]) (*connect.Response[hubv1.AttachFileResponse], error) {
	m := req.Msg
	if err := checkPane(m.GetPaneId()); err != nil {
		return nil, err
	}
	if len(m.GetContent()) > maxAttachment {
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("the attachment is larger than 20 MB"))
	}
	resp, err := call(ctx, s.sandbox.AttachFile, &sandboxv1.AttachFileRequest{
		PaneId:  m.GetPaneId(),
		Name:    m.GetName(),
		Content: m.GetContent(),
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.AttachFileResponse{
		Path: visibleText(resp.GetPath()),
		Name: visibleText(resp.GetName()),
		Size: resp.GetSize(),
	}), nil
}

func (s *Server) ArchiveSession(ctx context.Context, req *connect.Request[hubv1.ArchiveSessionRequest]) (*connect.Response[hubv1.ArchiveSessionResponse], error) {
	if err := checkPane(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	resp, err := call(ctx, s.sandbox.ArchivePane, &sandboxv1.ArchivePaneRequest{
		PaneId: req.Msg.GetPaneId(),
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.ArchiveSessionResponse{
		HistoryId: visibleText(resp.GetHistoryId()),
		TextPath:  visibleText(resp.GetTextPath()),
	}), nil
}

func (s *Server) StopSession(ctx context.Context, req *connect.Request[hubv1.StopSessionRequest]) (*connect.Response[hubv1.StopSessionResponse], error) {
	if err := checkPane(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	resp, err := call(ctx, s.sandbox.StopPane, &sandboxv1.StopPaneRequest{
		PaneId:  req.Msg.GetPaneId(),
		Restart: req.Msg.GetRestart(),
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&hubv1.StopSessionResponse{
		HistoryId: visibleText(resp.GetHistoryId()),
		TextPath:  visibleText(resp.GetTextPath()),
	}), nil
}
