// Package tsauth accepts HTTP requests only from an allowlist of
// Tailscale nodes. See docs/split/README.md, S3 and S9.
//
// A check of the user is not sufficient: the sandbox and the
// workstation of wdd are both untagged nodes of the same user. Thus
// the allowlist names nodes, by their stable IDs.
package tsauth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

// WhoIs finds the Tailscale identity of a remote address. local.Client
// has this method.
type WhoIs interface {
	WhoIs(ctx context.Context, remoteAddr string) (*apitype.WhoIsResponse, error)
}

// Allowlist accepts the nodes in Allow, and denies all others.
type Allowlist struct {
	WhoIs WhoIs
	// Allow are the stable IDs of the nodes that can connect.
	Allow []tailcfg.StableNodeID
	// Name is the name of the listener, for the log.
	Name string
}

// ParseNodes parses a list of stable node IDs, separated by commas.
func ParseNodes(s string) ([]tailcfg.StableNodeID, error) {
	var out []tailcfg.StableNodeID
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if strings.ContainsAny(f, " \t/") {
			return nil, fmt.Errorf("bad node ID %q", f)
		}
		out = append(out, tailcfg.StableNodeID(f))
	}
	return out, nil
}

// Check returns an error if the lists cannot be used: the allowlist is
// empty, or a node is in allow and in deny.
func Check(allow, deny []tailcfg.StableNodeID) error {
	if len(allow) == 0 {
		return errors.New("no nodes are allowed")
	}
	for _, n := range deny {
		if slices.Contains(allow, n) {
			return fmt.Errorf("node %s is allowed and denied", n)
		}
	}
	return nil
}

// Middleware returns h with the check.
func (a *Allowlist) Middleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, err := a.WhoIs.WhoIs(r.Context(), r.RemoteAddr)
		switch {
		case err != nil || who == nil || who.Node == nil:
			a.deny(w, r, "no Tailscale identity")
		case !slices.Contains(a.Allow, who.Node.StableID):
			a.deny(w, r, fmt.Sprintf("node %s (%s) is not allowed", who.Node.StableID, who.Node.ComputedName))
		default:
			h.ServeHTTP(w, r)
		}
	})
}

func (a *Allowlist) deny(w http.ResponseWriter, r *http.Request, reason string) {
	log.Printf("%s: denied %s %s from %s: %s", a.Name, r.Method, r.URL.Path, r.RemoteAddr, reason)
	http.Error(w, "Forbidden", http.StatusForbidden)
}
