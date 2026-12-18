package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// The functions in this file act on the agent sessions, which run in
// Rex. A pane id is a Rex block (rexPaneID).

// errNoSession is returned when Rex has no such session.
var errNoSession = errors.New("no such session")

// errNotRexPane is returned for a pane id that is not a Rex block.
var errNotRexPane = errors.New("not a Rex pane")

// sessionExists reports whether the named session runs in Rex.
func sessionExists(ctx context.Context, name string) bool {
	_, ok := rexc.sessionByLabel(name)
	return ok
}

// paneSession returns the session name that owns paneID and the agent id
// that runs in it ("" when it isn't one we recognise).
func paneSession(ctx context.Context, paneID string) (name, agentID string, err error) {
	sessionID, blockID, ok := parseRexPaneID(paneID)
	if !ok {
		return "", "", errNotRexPane
	}
	s, ok := rexc.sessionByID(sessionID)
	if !ok {
		return "", "", errNoSession
	}
	if blockID == s.Agent {
		agentID = agentFromLabel(s.AgentLabel)
	}
	return s.Label, agentID, nil
}

// agentFromLabel returns the agent id stored in a Rex block label by
// createAgentSession, or "" when the label names no agent we know.
func agentFromLabel(label string) string {
	if label == agentName {
		return label
	}
	if _, ok := knownAgents[label]; ok {
		return label
	}
	return ""
}

// killSession ends the named session and its agent.
func killSession(ctx context.Context, name string) error {
	s, ok := rexc.sessionByLabel(name)
	if !ok {
		return errNoSession
	}
	return rexc.destroy(ctx, s.ID)
}

// sessionTermSize returns the terminal size of the named session's agent
// pane.
func sessionTermSize(ctx context.Context, name string) (rexTermSize, error) {
	s, ok := rexc.sessionByLabel(name)
	if !ok {
		return rexTermSize{}, errNoSession
	}
	return rexc.termSize(ctx, s.ID, s.Agent)
}

// restartSizes holds the terminal size of each session that a restart
// killed, by session name. The next start of that session uses the size,
// so the new agent does not get a resize event immediately after it
// starts.
var (
	restartSizesMu sync.Mutex
	restartSizes   = map[string]rexTermSize{}
)

// setRestartSize records size for the next start of the named session.
func setRestartSize(name string, size rexTermSize) {
	restartSizesMu.Lock()
	defer restartSizesMu.Unlock()
	restartSizes[name] = size
}

// takeRestartSize returns and removes the size that setRestartSize
// recorded for the named session.
func takeRestartSize(name string) (rexTermSize, bool) {
	restartSizesMu.Lock()
	defer restartSizesMu.Unlock()
	size, ok := restartSizes[name]
	delete(restartSizes, name)
	return size, ok
}

// renameSession gives a running session a new name.
func renameSession(ctx context.Context, oldName, newName string) error {
	s, ok := rexc.sessionByLabel(oldName)
	if !ok {
		return errNoSession
	}
	return rexc.rename(ctx, s.ID, newName)
}

// sessionCreated returns when the named session started, in unix
// seconds. History ids use it.
func sessionCreated(ctx context.Context, name string) (int64, bool) {
	s, ok := rexc.sessionByLabel(name)
	return s.Created, ok && s.Created != 0
}

// captureScrollback returns the whole scrollback of the session's agent
// pane, with ANSI styles.
func captureScrollback(ctx context.Context, name string) (string, error) {
	s, ok := rexc.sessionByLabel(name)
	if !ok {
		return "", errNoSession
	}
	out, err := rexc.formatScreen(ctx, s.ID, s.Agent, "vt")
	return normalizeVT(out), err
}

// capturePane returns the whole screen and scrollback of a pane, with
// ANSI styles.
func capturePane(ctx context.Context, paneID string) (string, error) {
	sessionID, blockID, ok := parseRexPaneID(paneID)
	if !ok {
		return "", errNotRexPane
	}
	out, err := rexc.formatScreen(ctx, sessionID, blockID, "vt")
	if err != nil {
		return "", err
	}
	return normalizeVT(out), nil
}

// normalizeVT turns Rex's vt rows, which end in CRLF, into LF-separated
// lines.
func normalizeVT(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// sendToPane delivers prompt as one bracketed paste followed by Enter.
// Bracketed paste tells the agent's TUI to treat newlines as text, so a
// multiline review arrives as one user turn.
func sendToPane(ctx context.Context, paneID, prompt string) error {
	sessionID, blockID, ok := parseRexPaneID(paneID)
	if !ok {
		return errNotRexPane
	}
	return rexc.paste(ctx, sessionID, blockID, prompt, true)
}

// resizePane sets the terminal of a Rex pane to size and makes webdiff
// its owner. It reports whether it resized the pane.
func resizePane(ctx context.Context, paneID string, size rexTermSize) (bool, error) {
	sessionID, blockID, ok := parseRexPaneID(paneID)
	if !ok {
		return false, errNotRexPane
	}
	return true, rexc.resize(ctx, sessionID, blockID, size)
}

// sendPaneKey presses one key (see allowedPaneKeys).
func sendPaneKey(ctx context.Context, paneID, key string) error {
	sessionID, blockID, ok := parseRexPaneID(paneID)
	if !ok {
		return errNotRexPane
	}
	k, ok := rexKeys[key]
	if !ok {
		return fmt.Errorf("unsupported key %q", key)
	}
	return rexc.key(ctx, sessionID, blockID, k)
}
