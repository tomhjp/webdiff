package tsauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

type fakeWhoIs map[string]tailcfg.StableNodeID

func (f fakeWhoIs) WhoIs(_ context.Context, addr string) (*apitype.WhoIsResponse, error) {
	id, ok := f[addr]
	if !ok {
		return nil, errors.New("unknown")
	}
	return &apitype.WhoIsResponse{
		Node: &tailcfg.Node{
			StableID: id,
		},
	}, nil
}

func TestAllowlist(t *testing.T) {
	a := &Allowlist{
		WhoIs: fakeWhoIs{
			"100.0.0.1:1": "nLaptop",
			"100.0.0.2:1": "nSandbox",
		},
		Allow: []tailcfg.StableNodeID{"nLaptop"},
		Name:  "test",
	}
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	for addr, want := range map[string]int{
		"100.0.0.1:1": http.StatusTeapot,
		"100.0.0.2:1": http.StatusForbidden,
		"100.0.0.3:1": http.StatusForbidden,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", addr, w.Code, want)
		}
	}
}

func TestCheck(t *testing.T) {
	allow, _ := ParseNodes("nA, nB")
	if err := Check(allow, []tailcfg.StableNodeID{"nC"}); err != nil {
		t.Error(err)
	}
	if err := Check(allow, []tailcfg.StableNodeID{"nB"}); err == nil {
		t.Error("a node that is allowed and denied is accepted")
	}
	if err := Check(nil, nil); err == nil {
		t.Error("an empty allowlist is accepted")
	}
	if _, err := ParseNodes("a b"); err == nil {
		t.Error("a bad node ID is accepted")
	}
}
