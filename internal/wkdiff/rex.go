package wkdiff

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// This file runs the rex CLI, as rexdiff does, in the session of
// REX_SESSION (or of REX_BLOCK).

// rexClient runs rex commands in the session of a block.
type rexClient struct {
	block   string // REX_BLOCK of this process
	session string
	bin     string
}

func newRexClient() (*rexClient, bool) {
	b := os.Getenv("REX_BLOCK")
	if b == "" {
		return nil, false
	}
	c := &rexClient{
		block:   b,
		session: os.Getenv("REX_SESSION"),
		bin:     rexBin(),
	}
	if c.session == "" {
		// "rex api call -s" takes only a session.
		out, err := c.run(context.Background(), "block", "inspect", b, "--json")
		var r struct {
			Session string `json:"session_id"`
		}
		if err != nil || json.Unmarshal(out, &r) != nil || r.Session == "" {
			return nil, false
		}
		c.session = r.Session
	}
	return c, true
}

func (c *rexClient) run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("rex %s: %w: %s", strings.Join(args[:min(len(args), 3)], " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// call calls a server method with args as JSON, and decodes the reply
// into reply if it is not nil. It calls in the session of c, or with no
// session if c has none.
func (c *rexClient) call(ctx context.Context, method string, args, reply any) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	argv := []string{"api", "call"}
	if c.session != "" {
		argv = append(argv, "-s", c.session)
	}
	out, err := c.run(ctx, append(argv, method, string(body))...)
	if err != nil || reply == nil {
		return err
	}
	return json.Unmarshal(out, reply)
}

// paste pastes text into a block without Enter.
func (c *rexClient) paste(ctx context.Context, block, text string) error {
	return c.call(ctx, "block.event", map[string]any{
		"block_id": block,
		"event": map[string]any{
			"type": "paste",
			"payload": map[string]string{
				"text": text,
			},
		},
	}, nil)
}

func (c *rexClient) focus(ctx context.Context, block string) error {
	return c.call(ctx, "session.focus_block", map[string]string{
		"block_id": block,
	}, nil)
}

// write types text into a block, as if the user typed it.
func (c *rexClient) write(ctx context.Context, block, text string) error {
	body, err := json.Marshal(map[string]string{
		"data": text,
	})
	if err != nil {
		return err
	}
	_, err = c.run(ctx, "block", "call", "-s", c.session, "-b", block, "write", string(body))
	return err
}

// blockExists reports whether a block is still in the session. It
// reports true if rex fails, so that an error does not look like a
// closed pane.
func (c *rexClient) blockExists(ctx context.Context, id string) bool {
	var reply struct {
		Blocks []struct {
			ID string `json:"block_id"`
		} `json:"blocks"`
	}
	if err := c.call(ctx, "session.list_blocks", struct{}{}, &reply); err != nil {
		return true
	}
	for _, b := range reply.Blocks {
		if b.ID == id {
			return true
		}
	}
	return false
}

// split makes a terminal block that runs argv beside the block of this
// process, and returns it. down puts it below, else at the right. ratio
// is the part of the space that this block keeps.
func (c *rexClient) split(ctx context.Context, label, cwd string, argv []string, down bool, ratio float64, focus bool) (string, error) {
	dir := "horizontal"
	if down {
		dir = "vertical"
	}
	var reply struct {
		Blocks []string `json:"block_ids"`
	}
	err := c.call(ctx, "session.new_split", map[string]any{
		"session_id": c.session,
		"anchor_id":  c.block,
		"direction":  dir,
		"side":       "after",
		"ratio":      ratio,
		"focus":      focus,
		"layout": map[string]any{
			"block": map[string]any{
				"flavor": "com.superlogical.terminal.shell",
				"label":  label,
				"options": map[string]any{
					"command": argv,
					"cwd":     cwd,
				},
			},
		},
	}, &reply)
	if err != nil {
		return "", err
	}
	if len(reply.Blocks) == 0 {
		return "", fmt.Errorf("session.new_split: no block")
	}
	return reply.Blocks[0], nil
}

func (c *rexClient) closeBlock(ctx context.Context, id string) error {
	return c.call(ctx, "block.close", map[string]string{
		"session_id": c.session,
		"block_id":   id,
	}, nil)
}

// This part needs Remote Control in the app (docs/wk/README.md, Remote
// Control): a program asks the app to do one of its own actions. Each
// call fails with "refused" when Remote Control is off, and callers
// ignore that.

// appRef is a Rex app, such as the iPhone. Its client ID changes each
// time the app connects again (for example after it was in the
// background), so appRef keeps what stays: the label, the platform, and
// who the app is (principalID).
type appRef struct {
	mu              sync.Mutex
	id              string
	label, platform string
	who             string // principalID of the app
	known           bool   // label, platform, and who are set
}

type clientInfo struct {
	ID   string `json:"client_id"`
	Info struct {
		Kind     string `json:"kind"`
		Platform string `json:"platform"`
		Label    string `json:"label"`
	} `json:"info"`
	Principal struct {
		Kind    string `json:"kind"`
		Display string `json:"display"`
		Node    string `json:"node"`
		UserID  string `json:"user_id"`
	} `json:"principal"`
	State string `json:"connection_state"`
}

// principalID tells who a client is, as the server identified it: the
// Tailscale node and user for a client on Tailscale, and the name of the
// pairing for a paired device (rex pair), which has no other ID.
func principalID(cl clientInfo) string {
	p := cl.Principal
	switch p.Kind {
	case "tailscale":
		return "tailscale:" + p.UserID + ":" + p.Node
	default:
		return p.Kind + ":" + p.Display
	}
}

// findApp returns the connected client of the app a in clients. It is
// the client with the same label, platform, and principal. If there is
// none, but exactly one connected app has the same label and platform,
// it is that app on another connection (for example, Tailscale first and
// rex pair after), and findApp returns it.
func findApp(a *appRef, clients []clientInfo) (clientInfo, bool) {
	var same []clientInfo
	for _, cl := range clients {
		if cl.Info.Kind != "app" || cl.Info.Platform != a.platform || cl.Info.Label != a.label || cl.State != "connected" {
			continue
		}
		if principalID(cl) == a.who {
			return cl, true
		}
		same = append(same, cl)
	}
	if len(same) == 1 {
		return same[0], true
	}
	return clientInfo{}, false
}

// newAppRef returns the app with a client ID, and reads what stays of it
// while it is connected.
func (c *rexClient) newAppRef(ctx context.Context, id string) *appRef {
	a := &appRef{
		id: id,
	}
	var reply struct {
		Client clientInfo `json:"client"`
	}
	if c.call(ctx, "client.inspect", map[string]string{"client_id": id}, &reply) == nil {
		a.label, a.platform, a.who, a.known = reply.Client.Info.Label, reply.Client.Info.Platform, principalID(reply.Client), true
	}
	return a
}

// currentID returns the client ID of the app now. It finds the
// connection of the app again, because the ID changes when the app
// connects again. If it cannot find it, it returns the last ID.
func (c *rexClient) currentID(ctx context.Context, a *appRef) string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c.refresh(ctx, a)
	return a.id
}

// refresh finds the connection of the app now. The caller holds a.mu.
func (c *rexClient) refresh(ctx context.Context, a *appRef) error {
	if !a.known {
		return fmt.Errorf("app %s is gone", a.id)
	}
	var reply struct {
		Clients []clientInfo `json:"clients"`
	}
	if err := c.call(ctx, "client.list", struct{}{}, &reply); err != nil {
		return err
	}
	if cl, ok := findApp(a, reply.Clients); ok {
		a.id, a.who = cl.ID, principalID(cl)
		return nil
	}
	return fmt.Errorf("app %q (%s) is not connected", a.label, a.platform)
}

// perform asks the app to do action, on block if it is not "". If the app
// connected again since, it finds the new connection and tries again.
func (c *rexClient) perform(ctx context.Context, a *appRef, action string, args map[string]any, block string) error {
	if a == nil || a.id == "" {
		return fmt.Errorf("no app")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	try := func() error {
		req := map[string]any{
			"client_id":  a.id,
			"action":     action,
			"session_id": c.session,
		}
		if args != nil {
			req["args"] = args
		}
		if block != "" {
			req["block_id"] = block
		}
		return c.call(ctx, "client.perform", req, nil)
	}
	err := try()
	if err != nil && (strings.Contains(err.Error(), "not_found") || strings.Contains(err.Error(), "client_unavailable")) {
		if rerr := c.refresh(ctx, a); rerr != nil {
			return fmt.Errorf("%v; %v", err, rerr)
		}
		err = try()
	}
	return err
}

// windowOrder returns the blocks of the tiled layout of the window that
// holds block, in the order of the layout (before, then after).
func (c *rexClient) windowOrder(ctx context.Context, block string) ([]string, error) {
	type node struct {
		Block string `json:"block_id"`
		Split *struct {
			Before *node `json:"before"`
			After  *node `json:"after"`
		} `json:"split"`
	}
	var view struct {
		Windows []struct {
			Layers []struct {
				Kind   string `json:"kind"`
				Layout *node  `json:"layout"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if err := c.call(ctx, "session.view", struct{}{}, &view); err != nil {
		return nil, err
	}
	var walk func(n *node, out []string) []string
	walk = func(n *node, out []string) []string {
		switch {
		case n == nil:
		case n.Split != nil:
			out = walk(n.Split.Before, out)
			out = walk(n.Split.After, out)
		case n.Block != "":
			out = append(out, n.Block)
		}
		return out
	}
	for _, w := range view.Windows {
		var order []string
		for _, l := range w.Layers {
			if l.Kind == "tiled" {
				order = walk(l.Layout, order)
			}
		}
		for _, b := range order {
			if b == block {
				return order, nil
			}
		}
	}
	return nil, fmt.Errorf("block %s not in a tiled layout", block)
}

// show makes the app show block: on an iPhone each pane is a page, and
// only the app's own actions change the page. The app has no action to
// focus one block, but pane.focus_next takes a block_id to start from,
// so this starts from the block before it in the layout. (The focus of
// the session is not a sign of the page: session.focus_block changes it,
// and the app does not follow.)
func (c *rexClient) show(ctx context.Context, app *appRef, block string) error {
	order, err := c.windowOrder(ctx, block)
	if err != nil {
		return err
	}
	if len(order) < 2 {
		return nil
	}
	i := slices.Index(order, block)
	prev := order[(i-1+len(order))%len(order)]
	return c.perform(ctx, app, "pane.focus_next", nil, prev)
}
