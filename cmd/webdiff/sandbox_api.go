package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1/sandboxv1alpha1connect"
	"github.com/tomhjp/webdiff/internal/loopback"
	"github.com/tomhjp/webdiff/internal/repostats"
	"github.com/tomhjp/webdiff/internal/tsauth"
	"github.com/tomhjp/webdiff/internal/worktree"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// sandboxAPI is the sandbox service of the split (see
// docs/split/README.md). Only wdd calls it. It gives facts and does
// actions that change only the sandbox.
//
// The RPCs that are not here yet return CodeUnimplemented from the
// embedded handler.
type sandboxAPI struct {
	sandboxv1alpha1connect.UnimplementedSandboxServiceHandler
}

// sandboxAPIHandler returns the handler of the sandbox listener: the
// Connect service and the export repos.
func sandboxAPIHandler() http.Handler {
	mux := http.NewServeMux()
	path, h := sandboxv1alpha1connect.NewSandboxServiceHandler(&sandboxAPI{})
	mux.Handle(path, h)
	mux.Handle("/git/", exportHandler())
	return mux
}

func protoKind(kind string) sandboxv1.CheckoutKind {
	switch kind {
	case "repos":
		return sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO
	case "worktrees":
		return sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	}
	return sandboxv1.CheckoutKind_CHECKOUT_KIND_UNSPECIFIED
}

func protoRef(kind, name string) *sandboxv1.CheckoutRef {
	return &sandboxv1.CheckoutRef{
		Kind: protoKind(kind),
		Name: name,
	}
}

// resolveProtoRef finds the checkout of ref.
func resolveProtoRef(ref *sandboxv1.CheckoutRef) (repoRef, error) {
	var kind string
	switch ref.GetKind() {
	case sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO:
		kind = "repos"
	case sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE:
		kind = "worktrees"
	default:
		return repoRef{}, connect.NewError(connect.CodeInvalidArgument, errors.New("bad checkout kind"))
	}
	r, ok := resolveRepoRef("/" + kind + "/" + ref.GetName() + "/")
	if !ok {
		return repoRef{}, connect.NewError(connect.CodeNotFound, fmt.Errorf("no checkout %s/%s", kind, ref.GetName()))
	}
	return r, nil
}

func protoSummary(s repostats.Summary) *sandboxv1.Summary {
	return &sandboxv1.Summary{
		Files:      int32(s.Files),
		Insertions: int32(s.Ins),
		Deletions:  int32(s.Del),
	}
}

func timeProto(unix int64) *timestamppb.Timestamp {
	if unix == 0 {
		return nil
	}
	return timestamppb.New(time.Unix(unix, 0))
}

func (*sandboxAPI) GetInfo(ctx context.Context, _ *connect.Request[sandboxv1.GetInfoRequest]) (*connect.Response[sandboxv1.GetInfoResponse], error) {
	home, _ := os.UserHomeDir()
	var onMain []string
	for name := range onMainRepos {
		onMain = append(onMain, name)
	}
	slices.Sort(onMain)
	return connect.NewResponse(&sandboxv1.GetInfoResponse{
		RootDir:      rootDir,
		HomeDir:      home,
		BranchPrefix: defaultBranchPrefix,
		OnMainRepos:  onMain,
		DefaultAgent: agentName,
		Agents:       agentChoices(),
		MaxSessions:  maxCheckoutSessions,
	}), nil
}

func (*sandboxAPI) ListCheckouts(ctx context.Context, _ *connect.Request[sandboxv1.ListCheckoutsRequest]) (*connect.Response[sandboxv1.ListCheckoutsResponse], error) {
	if statsManager == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("no repo stats"))
	}
	targets, err := statsManager.Current(ctx)
	if err != nil {
		return nil, err
	}
	// The remotes and the export repo are the same for the worktrees of
	// one repo, so look them up one time for each repo.
	type repoInfo struct {
		export  string
		remote  string
		remotes []*sandboxv1.Remote
		main    string
	}
	byCommon := map[string]repoInfo{}
	resp := &sandboxv1.ListCheckoutsResponse{}
	for _, t := range targets {
		c := &sandboxv1.Checkout{
			Ref:         protoRef(string(t.Kind), t.Name),
			Path:        t.Path,
			ParentRepo:  t.ParentRepo,
			Broken:      t.Broken,
			Error:       t.Error,
			Branch:      t.Branch,
			HeadSha:     t.HeadSHA,
			AllChanges:  protoSummary(t.AllChanges),
			CommitCount: int32(t.Commits),
			Uncommitted: protoSummary(t.Uncommitted),
		}
		if !t.Created.IsZero() {
			c.Created = timestamppb.New(t.Created)
		}
		for _, cm := range t.CommitList {
			pc := &sandboxv1.Commit{
				Sha:        cm.SHA,
				Subject:    cm.Subject,
				Summary:    protoSummary(cm.Summary),
				IssueLines: cm.IssueLines,
			}
			if !cm.Committed.IsZero() {
				pc.Committed = timestamppb.New(cm.Committed)
			}
			c.Commits = append(c.Commits, pc)
		}
		if !t.Broken {
			if name, common, err := exportRepoFor(ctx, t.Path); err == nil {
				info, ok := byCommon[common]
				if !ok {
					info.export = name
					info.remote, _ = defaultRemote(t.Path)
					info.remotes = gitRemotes(ctx, t.Path)
					info.main = worktree.MainBranch(t.Path, info.remote)
					byCommon[common] = info
				}
				c.ExportRepo = info.export
				c.DefaultRemote = info.remote
				c.Remotes = info.remotes
				c.MainBranch = info.main
			}
		}
		resp.Checkouts = append(resp.Checkouts, c)
	}
	return connect.NewResponse(resp), nil
}

// gitRemotes returns the remotes of the repo at dir and their fetch
// URLs.
func gitRemotes(ctx context.Context, dir string) []*sandboxv1.Remote {
	out, err := gitRun(ctx, dir, "", nil, "config", "--get-regexp", `^remote\..*\.url$`)
	if err != nil {
		return nil
	}
	var remotes []*sandboxv1.Remote
	for _, line := range strings.Split(out, "\n") {
		key, url, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".url")
		remotes = append(remotes, &sandboxv1.Remote{
			Name:     name,
			FetchUrl: url,
		})
	}
	return remotes
}

func (*sandboxAPI) Snapshot(ctx context.Context, req *connect.Request[sandboxv1.SnapshotRequest]) (*connect.Response[sandboxv1.SnapshotResponse], error) {
	ref, err := resolveProtoRef(req.Msg.GetRef())
	if err != nil {
		return nil, err
	}
	snap, err := snapshotCheckout(ctx, ref)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	resp := &sandboxv1.SnapshotResponse{
		ExportRepo:  snap.ExportRepo,
		RefPrefix:   snap.RefPrefix,
		HeadSha:     snap.Head,
		MainRef:     snap.MainRef,
		MainSha:     snap.MainSHA,
		SnapshotSha: snap.Snapshot,
	}
	for _, f := range snap.Omitted {
		resp.Omitted = append(resp.Omitted, &sandboxv1.OmittedFile{
			Path: f.Path,
			Size: f.Size,
		})
	}
	return connect.NewResponse(resp), nil
}

func (*sandboxAPI) ListSessions(ctx context.Context, _ *connect.Request[sandboxv1.ListSessionsRequest]) (*connect.Response[sandboxv1.ListSessionsResponse], error) {
	panes, err := listAllPanes(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	spinning := spinningSessions()
	resp := &sandboxv1.ListSessionsResponse{}
	for _, p := range panes {
		pane := &sandboxv1.Pane{
			Id:       p.PaneID,
			Session:  p.Session,
			Index:    p.Index,
			Command:  p.Command,
			Title:    p.Title,
			LastUsed: timeProto(p.LastUsed),
			Spinning: spinning[p.Session],
		}
		if _, n, ok := parseSessionName(p.Session); ok {
			pane.Managed = true
			pane.N = int32(n)
			if ref, ok := sessionRepoRef(p.Session); ok {
				pane.Ref = protoRef(ref.kind, ref.name)
			}
			_, agent, _ := paneSession(ctx, p.PaneID)
			pane.Agent = agent
		}
		resp.Panes = append(resp.Panes, pane)
	}
	return connect.NewResponse(resp), nil
}

// spinningSessions returns the names of the sessions whose agents work
// now.
func spinningSessions() map[string]bool {
	out := map[string]bool{}
	for _, s := range rexc.snapshot() {
		if s.spinning {
			out[s.Label] = true
		}
	}
	return out
}

func (*sandboxAPI) ListHistory(ctx context.Context, req *connect.Request[sandboxv1.ListHistoryRequest]) (*connect.Response[sandboxv1.ListHistoryResponse], error) {
	live := map[string]bool{}
	for _, name := range liveSessionNames(ctx) {
		live[name] = true
	}
	var metas []historyMeta
	if req.Msg.GetStoppedOnly() {
		metas = stoppedSessions(live)
	} else {
		metas = listHistory()
	}
	var kind, name string
	if r := req.Msg.GetRef(); r != nil {
		switch r.GetKind() {
		case sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO:
			kind = "repos"
		case sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE:
			kind = "worktrees"
		}
		name = r.GetName()
	}
	resp := &sandboxv1.ListHistoryResponse{}
	for _, m := range metas {
		if kind != "" && (m.Kind != kind || m.Name != name) {
			continue
		}
		e := &sandboxv1.HistoryEntry{
			Id:           m.ID,
			Session:      m.Session,
			Branch:       m.Branch,
			Started:      timeProto(m.Started),
			Updated:      timeProto(m.Updated),
			Live:         m.Live,
			Running:      live[m.Session],
			HasPiSession: piSessionIDRE.MatchString(m.PiSession),
		}
		if m.Kind != "" {
			e.Ref = protoRef(m.Kind, m.Name)
		}
		resp.Entries = append(resp.Entries, e)
	}
	return connect.NewResponse(resp), nil
}

// The events of Watch. sandboxEvents fans them out to the streams.
var sandboxEvents = &eventHub[*sandboxv1.WatchResponse]{}

// notifyAgentComments tells the Watch streams that the agent comments
// of ref changed.
func notifyAgentComments(ref repoRef) {
	sandboxEvents.publish(&sandboxv1.WatchResponse{
		Event: &sandboxv1.WatchResponse_AgentCommentsChanged{
			AgentCommentsChanged: &sandboxv1.AgentCommentsChanged{
				Ref: protoRef(ref.kind, ref.name),
			},
		},
	})
}

func (*sandboxAPI) Watch(ctx context.Context, _ *connect.Request[sandboxv1.WatchRequest], stream *connect.ServerStream[sandboxv1.WatchResponse]) error {
	events, cancel := sandboxEvents.subscribe()
	defer cancel()
	turns, cancelTurns := subscribeTurnEvents()
	defer cancelTurns()
	if err := stream.Send(&sandboxv1.WatchResponse{
		Event: &sandboxv1.WatchResponse_Hello{
			Hello: &sandboxv1.Hello{},
		},
	}); err != nil {
		return err
	}

	// The stats manager tells that something changed, not what. Keep
	// the last targets, and send an event for each one that changed.
	var last map[string]repostats.Target
	var changed <-chan struct{}
	statsTick := func() error {
		if statsManager == nil {
			return nil
		}
		_, _, changed = statsManager.Watch("", "")
		targets, err := statsManager.Current(ctx)
		if err != nil {
			return err
		}
		now := make(map[string]repostats.Target, len(targets))
		for _, t := range targets {
			now[string(t.Kind)+"/"+t.Name] = t
		}
		if last != nil {
			added := len(now) != len(last)
			for k, t := range now {
				old, ok := last[k]
				if !ok {
					added = true
					continue
				}
				if !sameTarget(old, t) {
					if err := stream.Send(&sandboxv1.WatchResponse{
						Event: &sandboxv1.WatchResponse_CheckoutChanged{
							CheckoutChanged: &sandboxv1.CheckoutChanged{
								Ref: protoRef(string(t.Kind), t.Name),
							},
						},
					}); err != nil {
						return err
					}
				}
			}
			if added {
				if err := stream.Send(&sandboxv1.WatchResponse{
					Event: &sandboxv1.WatchResponse_CheckoutsChanged{
						CheckoutsChanged: &sandboxv1.CheckoutsChanged{},
					},
				}); err != nil {
					return err
				}
			}
		}
		last = now
		return nil
	}
	if err := statsTick(); err != nil {
		return err
	}

	// The set of sessions and their spinning state have no change
	// signal of their own here, so compare them each second.
	var lastSessions string
	sessionsKey := func() string {
		var parts []string
		for _, name := range liveSessionNames(ctx) {
			parts = append(parts, name)
		}
		for name := range spinningSessions() {
			parts = append(parts, name+"*")
		}
		sort.Strings(parts)
		return strings.Join(parts, "\n")
	}
	lastSessions = sessionsKey()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			if err := statsTick(); err != nil {
				return err
			}
		case ev, ok := <-events:
			if !ok {
				return errEventsLost
			}
			if err := stream.Send(ev); err != nil {
				return err
			}
		case ev, ok := <-turns:
			if !ok {
				return nil
			}
			if err := stream.Send(&sandboxv1.WatchResponse{
				Event: &sandboxv1.WatchResponse_TurnEnded{
					TurnEnded: &sandboxv1.TurnEnded{
						Ref:     protoRef(ev.Kind, ev.Name),
						Session: ev.Session,
						Time:    timestamppb.New(time.UnixMilli(ev.TS)),
					},
				},
			}); err != nil {
				return err
			}
		case <-tick.C:
			if k := sessionsKey(); k != lastSessions {
				lastSessions = k
				if err := stream.Send(&sandboxv1.WatchResponse{
					Event: &sandboxv1.WatchResponse_SessionsChanged{
						SessionsChanged: &sandboxv1.SessionsChanged{},
					},
				}); err != nil {
					return err
				}
			}
		case <-keepalive.C:
			// A Hello is harmless, and it finds a dead peer.
			if err := stream.Send(&sandboxv1.WatchResponse{
				Event: &sandboxv1.WatchResponse_Hello{
					Hello: &sandboxv1.Hello{},
				},
			}); err != nil {
				return err
			}
		}
	}
}

// sameTarget reports whether a and b show the same state. The tree of
// the working tree is in the test, so that an edit that keeps the line
// counts also sends an event.
func sameTarget(a, b repostats.Target) bool {
	return a.Branch == b.Branch && a.HeadSHA == b.HeadSHA && a.WorkTree == b.WorkTree && a.AllChanges == b.AllChanges &&
		a.Uncommitted == b.Uncommitted && a.Commits == b.Commits && a.Broken == b.Broken && a.Error == b.Error
}

// eventHub fans events out to subscribers. A slow subscriber does not
// lose events in silence: when its buffer is full, publish closes its
// channel. Then its Watch stream ends with an error, and the client
// connects again and gets all state again.
type eventHub[T any] struct {
	mu   sync.Mutex
	subs map[chan T]struct{}
}

// subscribe returns a channel of the events, and a function that stops
// the subscription. The channel closes if the subscriber is too slow.
func (h *eventHub[T]) subscribe() (<-chan T, func()) {
	ch := make(chan T, 64)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[chan T]struct{}{}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *eventHub[T]) publish(ev T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
			log.Printf("sandbox events: a subscriber is slow; its stream stops")
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// errEventsLost is the error of a Watch stream that lost events.
var errEventsLost = connect.NewError(connect.CodeUnavailable, errors.New("events were lost; connect again"))

// startSandboxAPI starts the listeners of the sandbox service. port is
// the port on the Tailscale IPs, where only the nodes in hubNodes can
// connect. devAddr is a loopback address with no check. Both can be "".
// A listener that cannot start stops webdiff.
func startSandboxAPI(ts *tailscaleNode, port, hubNodes, devAddr string, errCh chan<- error) {
	h := sandboxAPIHandler()
	serve := func(addr string, h http.Handler) {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sandbox service: listen %s: %v\n", addr, err)
			os.Exit(1)
		}
		fmt.Printf("Sandbox service on %s\n", addr)
		srv := &http.Server{
			Handler:           h,
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() { errCh <- srv.Serve(ln) }()
	}
	if port != "" {
		nodes, err := tsauth.ParseNodes(hubNodes)
		if err == nil {
			err = tsauth.Check(nodes, nil)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "-hub-nodes: %v\n", err)
			os.Exit(2)
		}
		checked := (&tsauth.Allowlist{
			WhoIs: ts.lc,
			Allow: nodes,
			Name:  "sandbox service",
		}).Middleware(h)
		for _, ip := range ts.ips {
			serve(net.JoinHostPort(ip.String(), port), checked)
		}
	}
	if devAddr != "" {
		// No identity check: only a loopback address, and only
		// requests with a loopback Host (see package loopback).
		if err := loopback.CheckAddr(devAddr); err != nil {
			fmt.Fprintf(os.Stderr, "-sandbox-api-listen: %v\n", err)
			os.Exit(2)
		}
		serve(devAddr, loopback.Handler(h))
	}
}
