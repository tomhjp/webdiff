package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	terminal "github.com/buildkite/terminal-to-html/v3"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
)

// The session RPCs of the sandbox service. Each one does what the HTTP
// handler of today does (see docs/split/current-api.md).

// protoKeys maps the keys of SendKey to the tmux key names of
// allowedPaneKeys.
var protoKeys = map[sandboxv1.Key]string{
	sandboxv1.Key_KEY_LEFT:   "Left",
	sandboxv1.Key_KEY_UP:     "Up",
	sandboxv1.Key_KEY_DOWN:   "Down",
	sandboxv1.Key_KEY_RIGHT:  "Right",
	sandboxv1.Key_KEY_ESCAPE: "Escape",
	sandboxv1.Key_KEY_ENTER:  "Enter",
	sandboxv1.Key_KEY_CTRL_T: "C-t",
}

// checkPaneID returns an error if id is not a tmux pane id or a Rex pane
// id.
func checkPaneID(id string) error {
	if isRexPane(id) {
		return nil
	}
	if len(id) > 1 && id[0] == '%' && strings.Trim(id[1:], "0123456789") == "" {
		return nil
	}
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("bad pane id %q", id))
}

// managedPane returns the session of a webdiff pane, or an error for
// another pane.
func managedPane(ctx context.Context, paneID string) (string, error) {
	if err := checkPaneID(paneID); err != nil {
		return "", err
	}
	name, status, msg := webdiffSessionForPane(ctx, paneID)
	switch {
	case status == 0:
		return name, nil
	case status == 403:
		return "", connect.NewError(connect.CodePermissionDenied, errors.New(msg))
	default:
		return "", connect.NewError(connect.CodeUnavailable, errors.New(msg))
	}
}

func (*sandboxAPI) StartSession(ctx context.Context, req *connect.Request[sandboxv1.StartSessionRequest]) (*connect.Response[sandboxv1.StartSessionResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	agentID := req.Msg.GetAgent()
	n := int(req.Msg.GetN())
	if n == 0 {
		n = 1
	}
	if n < 1 || n > maxCheckoutSessions {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad session number"))
	}
	var piSession string
	switch {
	case req.Msg.GetResumeHistoryId() != "":
		var status int
		var msg string
		piSession, n, status, msg = resumablePiSession(req.Msg.GetResumeHistoryId(), ref)
		if status != 0 {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
		}
		agentID = piAgentName
	case req.Msg.GetNewSession():
		free, release, err := reserveFreeSession(ctx, ref.abs)
		if err != nil {
			return nil, connect.NewError(connect.CodeResourceExhausted, err)
		}
		defer release()
		n = free
	}
	pane, err := ensureAgentSession(ctx, ref.abs, n, agentID, piSession)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	name, _ := resolveAgent(agentID)
	if _, live, _ := paneSession(ctx, pane.ID); live != "" {
		name = live
	}
	return connect.NewResponse(&sandboxv1.StartSessionResponse{
		PaneId:  pane.ID,
		Session: checkoutSessionName(ref.abs, n),
		N:       int32(n),
		Agent:   name,
		Started: strings.HasSuffix(pane.Label, "(just spawned)"),
	}), nil
}

// Limits of StreamPane, as in handlePaneStream.
const (
	paneStreamPoll    = 250 * time.Millisecond
	paneStreamMinEmit = 750 * time.Millisecond
)

func (*sandboxAPI) StreamPane(ctx context.Context, req *connect.Request[sandboxv1.StreamPaneRequest], stream *connect.ServerStream[sandboxv1.StreamPaneResponse]) error {
	paneID := req.Msg.GetPaneId()
	if err := checkPaneID(paneID); err != nil {
		return err
	}
	var changes <-chan struct{}
	var poll <-chan time.Time
	if sessionID, blockID, ok := parseRexPaneID(paneID); ok {
		if rexc == nil {
			return connect.NewError(connect.CodeUnavailable, errors.New("rex is not available"))
		}
		ch, stop := rexc.watchBlock(sessionID, blockID)
		defer stop()
		changes = ch
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		poll = t.C
	} else {
		t := time.NewTicker(paneStreamPoll)
		defer t.Stop()
		poll = t.C
	}
	var last []string
	var lastRaw string
	var lastEmit time.Time
	sent := false
	dirty := true
	flush := time.NewTimer(time.Hour)
	flush.Stop()
	defer flush.Stop()
	emit := func() error {
		if !dirty {
			return nil
		}
		if wait := paneStreamMinEmit - time.Since(lastEmit); !lastEmit.IsZero() && wait > 0 {
			flush.Reset(wait)
			return nil
		}
		dirty = false
		out, err := capturePane(ctx, paneID)
		if err != nil {
			return connect.NewError(connect.CodeUnavailable, err)
		}
		if out == lastRaw && sent {
			return nil
		}
		lastRaw = out
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if out == "" {
			lines = nil
		}
		msg := &sandboxv1.StreamPaneResponse{}
		if !sent {
			msg.Reset_ = true
			msg.Append = toBytes(lines)
		} else {
			drop, keep, appendLines := streamDelta(last, lines)
			if drop == 0 && keep == len(last) && len(appendLines) == 0 {
				return nil
			}
			msg.Drop, msg.Keep, msg.Append = int32(drop), int32(keep), toBytes(appendLines)
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
		sent = true
		last = lines
		lastEmit = time.Now()
		return nil
	}
	if err := emit(); err != nil {
		return err
	}
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-keepalive.C:
			// A delta that changes nothing finds a dead peer.
			if err := stream.Send(&sandboxv1.StreamPaneResponse{
				Keep: int32(len(last)),
			}); err != nil {
				return err
			}
			continue
		case <-changes:
			dirty = true
		case <-poll:
			dirty = true
		case <-flush.C:
		}
		if err := emit(); err != nil {
			return err
		}
	}
}

func toBytes(lines []string) [][]byte {
	out := make([][]byte, len(lines))
	for i, l := range lines {
		out[i] = []byte(l)
	}
	return out
}

func (*sandboxAPI) SendKey(ctx context.Context, req *connect.Request[sandboxv1.SendKeyRequest]) (*connect.Response[sandboxv1.SendKeyResponse], error) {
	if err := checkPaneID(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	key, ok := protoKeys[req.Msg.GetKey()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unsupported key"))
	}
	if err := sendPaneKey(ctx, req.Msg.GetPaneId(), key); err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	return connect.NewResponse(&sandboxv1.SendKeyResponse{}), nil
}

func (*sandboxAPI) SendText(ctx context.Context, req *connect.Request[sandboxv1.SendTextRequest]) (*connect.Response[sandboxv1.SendTextResponse], error) {
	if err := checkPaneID(req.Msg.GetPaneId()); err != nil {
		return nil, err
	}
	if req.Msg.GetText() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no text"))
	}
	if err := sendToPane(ctx, req.Msg.GetPaneId(), req.Msg.GetText()); err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	return connect.NewResponse(&sandboxv1.SendTextResponse{}), nil
}

func (*sandboxAPI) SendToCheckout(ctx context.Context, req *connect.Request[sandboxv1.SendToCheckoutRequest]) (*connect.Response[sandboxv1.SendToCheckoutResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	n := int(req.Msg.GetN())
	if n == 0 {
		n = 1
	}
	if n < 1 || n > maxCheckoutSessions {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad session number"))
	}
	if req.Msg.GetText() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no text"))
	}
	pane, err := ensureAgentSession(ctx, ref.abs, n, "", "")
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	if err := sendToPane(ctx, pane.ID, req.Msg.GetText()); err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	return connect.NewResponse(&sandboxv1.SendToCheckoutResponse{
		PaneId:  pane.ID,
		Started: strings.HasSuffix(pane.Label, "(just spawned)"),
	}), nil
}

func (*sandboxAPI) ResizePane(ctx context.Context, req *connect.Request[sandboxv1.ResizePaneRequest]) (*connect.Response[sandboxv1.ResizePaneResponse], error) {
	m := req.Msg
	if _, err := managedPane(ctx, m.GetPaneId()); err != nil {
		return nil, err
	}
	if m.GetColumns() <= 0 || m.GetRows() <= 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("columns and rows must be positive"))
	}
	size := rexTermSize{
		Columns: min(max(int(m.GetColumns()), minPaneColumns), maxPaneColumns),
		Rows:    min(max(int(m.GetRows()), minPaneRows), maxPaneRows),
	}
	if w, h := int(m.GetCellWidthPx()), int(m.GetCellHeightPx()); w > 0 && w <= maxCellPx && h > 0 && h <= maxCellPx {
		size.CellWidthPx, size.CellHeightPx = w, h
	}
	resized, err := resizePane(ctx, m.GetPaneId(), size)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	return connect.NewResponse(&sandboxv1.ResizePaneResponse{
		Resized: resized,
		Columns: int32(size.Columns),
		Rows:    int32(size.Rows),
	}), nil
}

func (*sandboxAPI) AttachFile(ctx context.Context, req *connect.Request[sandboxv1.AttachFileRequest]) (*connect.Response[sandboxv1.AttachFileResponse], error) {
	m := req.Msg
	session, err := managedPane(ctx, m.GetPaneId())
	if err != nil {
		return nil, err
	}
	if len(m.GetContent()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("no content"))
	}
	if len(m.GetContent()) > maxAttachmentBytes {
		return nil, connect.NewError(connect.CodeResourceExhausted, fmt.Errorf("attachment too large (%d bytes, max %d)", len(m.GetContent()), maxAttachmentBytes))
	}
	if attachmentsRoot == "" {
		return nil, connect.NewError(connect.CodeInternal, errors.New("attachments root not configured"))
	}
	dir := filepath.Join(attachmentsRoot, session)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := sanitizeAttachmentName(m.GetName())
	final := filepath.Join(dir, fmt.Sprintf("%d-%s", time.Now().UnixNano(), name))
	if err := os.WriteFile(final, m.GetContent(), 0600); err != nil {
		return nil, err
	}
	return connect.NewResponse(&sandboxv1.AttachFileResponse{
		Path: final,
		Name: name,
		Size: int64(len(m.GetContent())),
	}), nil
}

func (*sandboxAPI) ArchivePane(ctx context.Context, req *connect.Request[sandboxv1.ArchivePaneRequest]) (*connect.Response[sandboxv1.ArchivePaneResponse], error) {
	session, err := managedPane(ctx, req.Msg.GetPaneId())
	if err != nil {
		return nil, err
	}
	id := snapshotSessionHistory(ctx, session)
	return connect.NewResponse(&sandboxv1.ArchivePaneResponse{
		HistoryId: id,
		TextPath:  writeHistoryText(id),
	}), nil
}

func (*sandboxAPI) StopPane(ctx context.Context, req *connect.Request[sandboxv1.StopPaneRequest]) (*connect.Response[sandboxv1.StopPaneResponse], error) {
	name, err := managedPane(ctx, req.Msg.GetPaneId())
	if err != nil {
		return nil, err
	}
	id := snapshotSessionHistory(ctx, name)
	var size rexTermSize
	if req.Msg.GetRestart() {
		if s, err := sessionTermSize(ctx, name); err == nil {
			size = s
		} else {
			log.Printf("restart %s: read terminal size: %v", name, err)
		}
	}
	if err := killSession(ctx, name); err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	clearSessionLive(name)
	if size.Columns > 0 && size.Rows > 0 {
		setRestartSize(name, size)
	}
	return connect.NewResponse(&sandboxv1.StopPaneResponse{
		HistoryId: id,
		TextPath:  writeHistoryText(id),
	}), nil
}

// writeHistoryText writes the plain-text scrollback of archive id to
// <historyRoot>/<id>.txt, for an agent to read, and returns the path. It
// returns "" if there is no archive.
func writeHistoryText(id string) string {
	if id == "" || !historyIDRE.MatchString(id) {
		return ""
	}
	m, ok := readHistoryMeta(id)
	if !ok {
		return ""
	}
	ansi, err := readHistoryANSI(id)
	if err != nil {
		return ""
	}
	screen, _ := terminal.NewScreen()
	screen.Write(ansi)
	var out strings.Builder
	fmt.Fprintf(&out, "# session %s", m.Name)
	if m.Branch != "" {
		fmt.Fprintf(&out, " (%s)", m.Branch)
	}
	fmt.Fprintf(&out, " — started %s\n", time.Unix(m.Started, 0).Format("2006-01-02 15:04"))
	out.WriteString("# scrollback, escapes removed\n\n")
	out.WriteString(screen.AsPlainText())
	out.WriteByte('\n')
	path := filepath.Join(historyRoot, id+".txt")
	if err := os.WriteFile(path, []byte(out.String()), 0600); err != nil {
		return ""
	}
	return path
}
