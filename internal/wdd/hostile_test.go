package wdd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1/sandboxv1alpha1connect"
)

// The tests in this file give wdd bad data, as a hostile sandbox can
// (docs/split/README.md, S4). wdd must refuse it.

// fakeSandbox is a sandbox service that answers Snapshot with snap.
type fakeSandbox struct {
	sandboxv1alpha1connect.UnimplementedSandboxServiceHandler
	snap *sandboxv1.SnapshotResponse
}

func (f *fakeSandbox) Snapshot(context.Context, *connect.Request[sandboxv1.SnapshotRequest]) (*connect.Response[sandboxv1.SnapshotResponse], error) {
	return connect.NewResponse(f.snap), nil
}

func newFakeServer(t *testing.T, f *fakeSandbox) *Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(sandboxv1alpha1connect.NewSandboxServiceHandler(f))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s, err := New(Config{
		Sandbox: srv.URL,
		DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSnapshotFromHostileSandbox(t *testing.T) {
	sha := strings.Repeat("a", 40)
	good := func() *sandboxv1.SnapshotResponse {
		return &sandboxv1.SnapshotResponse{
			ExportRepo:  "proj-12345678",
			RefPrefix:   "refs/checkouts/worktrees/proj-feat/",
			HeadSha:     sha,
			SnapshotSha: sha,
		}
	}
	ref := &hubv1.CheckoutRef{
		Kind: hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE,
		Name: "proj-feat",
	}
	for _, tc := range []struct {
		name   string
		change func(*sandboxv1.SnapshotResponse)
	}{
		{"export with ..", func(r *sandboxv1.SnapshotResponse) { r.ExportRepo = "../../etc" }},
		{"export with a slash", func(r *sandboxv1.SnapshotResponse) { r.ExportRepo = "a/b" }},
		{"hidden export", func(r *sandboxv1.SnapshotResponse) { r.ExportRepo = ".git" }},
		{"empty export", func(r *sandboxv1.SnapshotResponse) { r.ExportRepo = "" }},
		{"prefix of another checkout", func(r *sandboxv1.SnapshotResponse) { r.RefPrefix = "refs/checkouts/worktrees/other/" }},
		{"prefix of all refs", func(r *sandboxv1.SnapshotResponse) { r.RefPrefix = "refs/" }},
		{"bad head", func(r *sandboxv1.SnapshotResponse) { r.HeadSha = "HEAD" }},
		{"head with an option", func(r *sandboxv1.SnapshotResponse) { r.HeadSha = "--upload-pack=x" }},
		{"bad snapshot", func(r *sandboxv1.SnapshotResponse) { r.SnapshotSha = sha[:39] }},
		{"bad main", func(r *sandboxv1.SnapshotResponse) { r.MainSha = "main" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := good()
			tc.change(resp)
			s := newFakeServer(t, &fakeSandbox{snap: resp})
			_, err := s.snapshotAndFetch(context.Background(), ref)
			if connect.CodeOf(err) != connect.CodeDataLoss {
				t.Errorf("err %v, want data loss", err)
			}
			// wdd made no mirror.
			if entries, _ := os.ReadDir(filepath.Join(s.cfg.DataDir, "mirrors")); len(entries) != 0 {
				t.Errorf("mirrors %v", entries)
			}
		})
	}
}

func TestApplyDeltaFromHostileSandbox(t *testing.T) {
	raw := [][]byte{[]byte("a"), []byte("b"), []byte("c")}
	for _, m := range []*sandboxv1.StreamPaneResponse{
		{Drop: -1},
		{Keep: -1},
		{Drop: 2, Keep: 2},
		{Keep: 4},
		{Drop: 1 << 30, Keep: 1 << 30},
	} {
		if _, err := applyDelta(raw, m); err == nil {
			t.Errorf("applyDelta(%v): no error", m)
		}
	}
	got, err := applyDelta(raw, &sandboxv1.StreamPaneResponse{
		Drop:   1,
		Keep:   2,
		Append: [][]byte{[]byte("d")},
	})
	if err != nil || len(got) != 3 || string(got[0]) != "b" || string(got[2]) != "d" {
		t.Errorf("applyDelta: %q, %v", got, err)
	}
	// A reset with too many lines keeps the last maxTerminalLines.
	many := make([][]byte, maxTerminalLines+10)
	for i := range many {
		many[i] = []byte("x")
	}
	many[len(many)-1] = []byte("last")
	got, err = applyDelta(raw, &sandboxv1.StreamPaneResponse{
		Reset_: true,
		Append: many,
	})
	if err != nil || len(got) != maxTerminalLines || string(got[len(got)-1]) != "last" {
		t.Errorf("reset: %d lines, %v", len(got), err)
	}
}

func TestHubRefFromHostileSandbox(t *testing.T) {
	for _, r := range []*sandboxv1.CheckoutRef{
		nil,
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: ""},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: ".."},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: "../x"},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: ".hidden"},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: "-flag"},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: "a\u202eb"},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO, Name: strings.Repeat("a", 201)},
		{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_UNSPECIFIED, Name: "proj"},
		{Kind: 99, Name: "proj"},
	} {
		if got, ok := hubRef(r); ok {
			t.Errorf("hubRef(%v) = %v, want no ref", r, got)
		}
	}
	if got, ok := hubRef(&sandboxv1.CheckoutRef{Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_WORKTREE, Name: "proj-feat"}); !ok || got.GetName() != "proj-feat" {
		t.Errorf("a good ref: %v, %v", got, ok)
	}
}

func TestFileLinksFromHostileSandbox(t *testing.T) {
	links := fileLinks([]*sandboxv1.Checkout{
		{
			Ref: &sandboxv1.CheckoutRef{
				Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO,
				Name: "proj",
			},
			Path: "/home/u/ai/proj",
		},
		{
			Ref: &sandboxv1.CheckoutRef{
				Kind: sandboxv1.CheckoutKind_CHECKOUT_KIND_REPO,
				Name: "../bad",
			},
			Path: "/home/u/ai/bad",
		},
	})
	for _, raw := range []string{
		"javascript:alert(1)",
		"vscode://file/etc/passwd",
		"zed://file/etc",
		"file:///etc/passwd",
		"file:///home/u/ai/proj/../../.ssh/id_ed25519",
		"file:///home/u/ai/project/x",
		"file:///home/u/ai/bad/x",
		"http:///no-host",
		"data:text/html,x",
	} {
		if l := links(raw); l != nil {
			t.Errorf("links(%q) = %v, want none", raw, l)
		}
	}
	l := links("file:///home/u/ai/proj/sub/../a.go#L12")
	if f := l.GetFile(); f.GetRef().GetName() != "proj" || f.GetPath() != "a.go" || f.GetLine() != 12 {
		t.Errorf("file link: %v", l)
	}
	if u := links("https://github.com/x/y").GetUrl(); u != "https://github.com/x/y" {
		t.Errorf("https link: %q", u)
	}
}

// A slow Watch subscriber loses its stream, and does not lose events in
// silence.
func TestHubEventsSlowSubscriber(t *testing.T) {
	var h eventHub
	slow, cancelSlow := h.subscribe()
	defer cancelSlow()
	for range 100 {
		h.publish(homeChanged())
	}
	n := 0
	for range slow {
		n++
	}
	if n != cap(slow) {
		t.Errorf("got %d events before the close, want %d", n, cap(slow))
	}
}
