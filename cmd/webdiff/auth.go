package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"tailscale.com/client/local"
)

// tailscaleNode is the local client of tailscaled and the Tailscale IPs
// of this node. The sandbox service of -sandbox-api-port listens on the
// IPs, and checks the node of each caller with the client.
type tailscaleNode struct {
	lc  *local.Client
	ips []netip.Addr
}

// newTailscaleNode gets the Tailscale IPs of this node from the system
// tailscaled. It fails if the node is not logged in or has no IPs: then
// webdiff stops, and does not listen on a wildcard address.
func newTailscaleNode(ctx context.Context) (*tailscaleNode, error) {
	lc := &local.Client{}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		return nil, fmt.Errorf("tailscale status (is tailscaled running?): %w", err)
	}
	if st.Self == nil || st.Self.UserID == 0 {
		return nil, errors.New("the tailscale node is not logged in")
	}
	if len(st.Self.TailscaleIPs) == 0 {
		return nil, errors.New("the tailscale node has no IPs")
	}
	return &tailscaleNode{
		lc:  lc,
		ips: st.Self.TailscaleIPs,
	}, nil
}
