// Package wdd is the trusted server of the split (see
// docs/split/README.md). It gets facts from the sandbox service, which is
// not trusted, renders the view models, keeps the state of the user, and
// serves the hub service to the clients. cmd/wdd runs it.
package wdd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1/hubv1alpha1connect"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1/sandboxv1alpha1connect"
	"github.com/tomhjp/webdiff/internal/prs"
)

// Config is the configuration of wdd. It comes from the workstation,
// never from the sandbox.
type Config struct {
	// Sandbox is the base URL of the sandbox service, for example
	// "http://100.91.196.156:9419".
	Sandbox string
	// DataDir holds the git mirrors and the state of the user.
	DataDir string
	// GitConfig, if not "", replaces the global git config of the
	// workstation for the git commands of wdd. Its pager (delta)
	// makes the look of the diffs.
	GitConfig string
	// HTTPClient connects to the sandbox. nil is a client with no
	// redirects.
	HTTPClient *http.Client
	// PRs configures the sources of the pull requests of the branches.
	// With no source, wdd shows no pull requests.
	PRs prs.Config
	// ImportBranchIssues is the file of branch issues of the webdiff of
	// before the split. wdd copies it when it has no branch issues of
	// its own.
	ImportBranchIssues string
}

// Limits on the data from the sandbox.
const (
	// maxSandboxMessage is the largest message from the sandbox.
	maxSandboxMessage = 64 << 20
	// sandboxCallTimeout is the time limit of a unary call.
	sandboxCallTimeout = 30 * time.Second
	// fetchTimeout is the time limit of a git fetch.
	fetchTimeout = 10 * time.Minute
)

// Server is wdd.
type Server struct {
	hubv1alpha1connect.UnimplementedHubServiceHandler

	cfg     Config
	sandbox sandboxv1alpha1connect.SandboxServiceClient
	state   *stateStore
	events  eventHub
	// prs is nil when the config has no source of pull requests.
	prs *prs.Tracker
	// issues are the issues that the user wrote for each branch.
	issues *prs.Store
	// fetchMu serializes the fetches into each mirror.
	fetchMu sync.Map // export repo -> *sync.Mutex
	// legacyMu serializes moveLegacyDrafts.
	legacyMu sync.Mutex
}

// New returns a server.
func New(cfg Config) (*Server, error) {
	u, err := url.Parse(cfg.Sandbox)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("bad sandbox URL %q", cfg.Sandbox)
	}
	if cfg.DataDir == "" {
		return nil, errors.New("no data directory")
	}
	for _, d := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "mirrors")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return nil, err
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			// A redirect from the sandbox could send wdd to another
			// host (S4).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	st, err := loadState(filepath.Join(cfg.DataDir, "state.json"))
	if err != nil {
		return nil, err
	}
	issues, err := openBranchIssues(cfg.DataDir, cfg.ImportBranchIssues)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg: cfg,
		sandbox: sandboxv1alpha1connect.NewSandboxServiceClient(cfg.HTTPClient, cfg.Sandbox,
			connect.WithReadMaxBytes(maxSandboxMessage)),
		state:  st,
		issues: issues,
	}
	if cfg.PRs.Enabled() {
		s.prs = prs.New(cfg.PRs)
	}
	return s, nil
}

// Handler returns the path and the handler of the hub service.
func (s *Server) Handler() (string, http.Handler) {
	return hubv1alpha1connect.NewHubServiceHandler(s)
}

// call runs a unary call to the sandbox with the time limit.
func call[Req, Resp any](ctx context.Context, f func(context.Context, *connect.Request[Req]) (*connect.Response[Resp], error), req *Req) (*Resp, error) {
	ctx, cancel := context.WithTimeout(ctx, sandboxCallTimeout)
	defer cancel()
	resp, err := f(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, sandboxError(err)
	}
	return resp.Msg, nil
}

// sandboxError makes an error of the sandbox into an error for the
// client. The text of the sandbox goes with it, as text.
func sandboxError(err error) error {
	code := connect.CodeOf(err)
	if code == connect.CodeUnknown {
		code = connect.CodeUnavailable
	}
	return connect.NewError(code, fmt.Errorf("sandbox: %w", err))
}

// namePattern is the pattern of the names from the sandbox that wdd
// puts in paths and refs: slugs and export repo names.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,199}$`)

// shaPattern is the pattern of a full SHA-1 or SHA-256.
var shaPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// stateStore keeps the state of the user in a JSON file.
type stateStore struct {
	path string
	mu   sync.Mutex
	data stateData
}

type stateData struct {
	// Selections maps "<kind>/<name>" to the excluded changes.
	Selections map[string][]string `json:"selections,omitempty"`
	// Drafts maps "<kind>/<name>" to the review drafts of the user.
	Drafts map[string][]draft `json:"drafts,omitempty"`
	// LegacyDraftsMoved is true after the drafts from before the split
	// moved from the sandbox (see moveLegacyDrafts).
	LegacyDraftsMoved bool `json:"legacyDraftsMoved,omitempty"`
}

func loadState(path string) (*stateStore, error) {
	st := &stateStore{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &st.data); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return st, nil
}

// update changes the state with f and writes it.
func (st *stateStore) update(f func(*stateData)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	f(&st.data)
	b, err := json.MarshalIndent(st.data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(st.path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), st.path)
}

func (st *stateStore) read(f func(*stateData)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f(&st.data)
}

// eventHub fans the hub events out to the Watch streams of the clients.
// A slow subscriber does not lose events in silence: when its buffer is
// full, publish closes its channel. Then its Watch stream ends with an
// error, and the client connects again and loads all views again.
type eventHub struct {
	mu   sync.Mutex
	subs map[chan *hubv1.WatchResponse]struct{}
}

// subscribe returns a channel of the events, and a function that stops
// the subscription. The channel closes if the subscriber is too slow.
func (h *eventHub) subscribe() (<-chan *hubv1.WatchResponse, func()) {
	ch := make(chan *hubv1.WatchResponse, 64)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[chan *hubv1.WatchResponse]struct{}{}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *eventHub) publish(ev *hubv1.WatchResponse) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
			log.Printf("hub events: a subscriber is slow; its stream stops")
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// errEventsLost is the error of a Watch stream that lost events.
var errEventsLost = connect.NewError(connect.CodeUnavailable, errors.New("events were lost; connect again"))

// Run follows the events of the sandbox until ctx ends, and sends them
// to the clients. It connects again after an error.
//
// Run returns when the pull request tracker has stopped too: its tail
// of the maintner log removes its temporary files when it stops.
func (s *Server) Run(ctx context.Context) {
	if s.prs != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.prs.Run(ctx)
		}()
		defer func() { <-done }()
	}
	backoff := time.Second
	for ctx.Err() == nil {
		err := s.followSandbox(ctx)
		if ctx.Err() != nil {
			return
		}
		log.Printf("sandbox events: %v; connecting again in %v", err, backoff)
		s.events.publish(&hubv1.WatchResponse{
			Event: &hubv1.WatchResponse_SandboxStatus{
				SandboxStatus: &hubv1.SandboxStatus{
					Connected: false,
					Error:     "the connection to the sandbox is down",
				},
			},
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (s *Server) followSandbox(ctx context.Context) error {
	stream, err := s.sandbox.Watch(ctx, connect.NewRequest(&sandboxv1.WatchRequest{}))
	if err != nil {
		return err
	}
	defer stream.Close()
	first := true
	for stream.Receive() {
		ev := stream.Msg()
		if first {
			first = false
			// The clients must get all state again: events can be lost
			// while the connection is down.
			s.events.publish(&hubv1.WatchResponse{
				Event: &hubv1.WatchResponse_SandboxStatus{
					SandboxStatus: &hubv1.SandboxStatus{
						Connected: true,
					},
				},
			})
			s.events.publish(homeChanged())
		}
		for _, out := range hubEvents(ev) {
			s.events.publish(out)
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	return errors.New("the stream ended")
}

func homeChanged() *hubv1.WatchResponse {
	return &hubv1.WatchResponse{
		Event: &hubv1.WatchResponse_HomeChanged{
			HomeChanged: &hubv1.HomeChanged{},
		},
	}
}

// hubEvents converts an event of the sandbox to the events of the
// clients.
func hubEvents(ev *sandboxv1.WatchResponse) []*hubv1.WatchResponse {
	switch e := ev.GetEvent().(type) {
	case *sandboxv1.WatchResponse_CheckoutChanged:
		ref, ok := hubRef(e.CheckoutChanged.GetRef())
		if !ok {
			return nil
		}
		return []*hubv1.WatchResponse{
			{
				Event: &hubv1.WatchResponse_CheckoutChanged{
					CheckoutChanged: &hubv1.CheckoutChanged{
						Ref: ref,
					},
				},
			},
			homeChanged(),
		}
	case *sandboxv1.WatchResponse_CheckoutsChanged:
		return []*hubv1.WatchResponse{homeChanged()}
	case *sandboxv1.WatchResponse_SessionsChanged:
		return []*hubv1.WatchResponse{
			{
				Event: &hubv1.WatchResponse_SessionsChanged{
					SessionsChanged: &hubv1.SessionsChanged{},
				},
			},
			homeChanged(),
		}
	case *sandboxv1.WatchResponse_TurnEnded:
		ref, ok := hubRef(e.TurnEnded.GetRef())
		if !ok {
			return nil
		}
		return []*hubv1.WatchResponse{
			{
				Event: &hubv1.WatchResponse_TurnEnded{
					TurnEnded: &hubv1.TurnEnded{
						Ref:     ref,
						Session: e.TurnEnded.GetSession(),
						Time:    e.TurnEnded.GetTime(),
					},
				},
			},
		}
	case *sandboxv1.WatchResponse_AgentCommentsChanged:
		ref, ok := hubRef(e.AgentCommentsChanged.GetRef())
		if !ok {
			return nil
		}
		return []*hubv1.WatchResponse{
			{
				Event: &hubv1.WatchResponse_CommentsChanged{
					CommentsChanged: &hubv1.CommentsChanged{
						Ref: ref,
					},
				},
			},
		}
	case *sandboxv1.WatchResponse_HistoryChanged:
		return []*hubv1.WatchResponse{
			{
				Event: &hubv1.WatchResponse_HistoryChanged{
					HistoryChanged: &hubv1.HistoryChanged{},
				},
			},
		}
	}
	return nil
}

func (s *Server) Watch(ctx context.Context, _ *connect.Request[hubv1.WatchRequest], stream *connect.ServerStream[hubv1.WatchResponse]) error {
	events, cancel := s.events.subscribe()
	defer cancel()
	hello := &hubv1.WatchResponse{
		Event: &hubv1.WatchResponse_Hello{
			Hello: &hubv1.Hello{},
		},
	}
	if err := stream.Send(hello); err != nil {
		return err
	}
	keepalive := time.NewTicker(30 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-events:
			if !ok {
				return errEventsLost
			}
			if err := stream.Send(ev); err != nil {
				return err
			}
		case <-keepalive.C:
			if err := stream.Send(hello); err != nil {
				return err
			}
		}
	}
}

// hubRef converts a checkout of the sandbox. ok is false if the name
// does not match namePattern.
func hubRef(r *sandboxv1.CheckoutRef) (*hubv1.CheckoutRef, bool) {
	if !namePattern.MatchString(r.GetName()) {
		return nil, false
	}
	var kind hubv1.CheckoutKind
	switch r.GetKind() {
	case sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO:
		kind = hubv1.CheckoutKind_CHECKOUT_KIND_REPO
	case sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE:
		kind = hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	default:
		return nil, false
	}
	return &hubv1.CheckoutRef{
		Kind: kind,
		Name: r.GetName(),
	}, true
}

// sandboxRef converts a checkout of a client.
func sandboxRef(r *hubv1.CheckoutRef) (*sandboxv1.CheckoutRef, error) {
	if !namePattern.MatchString(r.GetName()) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad checkout name"))
	}
	var kind sandboxv1.CheckoutKind
	switch r.GetKind() {
	case hubv1.CheckoutKind_CHECKOUT_KIND_REPO:
		kind = sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO
	case hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE:
		kind = sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad checkout kind"))
	}
	return &sandboxv1.CheckoutRef{
		Kind: kind,
		Name: r.GetName(),
	}, nil
}

// refKey is the key of a checkout in the state.
func refKey(r *hubv1.CheckoutRef) string {
	kind := "repos"
	if r.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		kind = "worktrees"
	}
	return kind + "/" + r.GetName()
}
