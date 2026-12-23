package wkdiff

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// This file lets wk diff and wk nav start again with a new binary, in
// the same terminal, when they get SIGUSR1 (deploy/restart-wk.sh). The
// view stops, and the process starts the new binary in its place
// (exec), with flags that keep the state of the view. The Rex block
// stays, so the layout of the panes stays.

// RestartMarker is in each binary that can restart on SIGUSR1.
// deploy/restart-wk.sh looks for it in the binary of a process before it
// sends the signal, because SIGUSR1 stops an older wk.
const RestartMarker = "wk-restart-on-sigusr1-v1"

// RestartError tells the caller to start the binary again with Flags.
// The keys are flag names, without the dash. They replace the values of
// the flags of the process.
type RestartError struct {
	Flags map[string]string
}

func (e *RestartError) Error() string {
	return fmt.Sprintf("restart with %v", slices.Sorted(maps.Keys(e.Flags)))
}

// restartFlags returns the flags that start the viewer again in the
// state that it has now.
func (v *viewer) restartFlags(ctx context.Context, tui bool) map[string]string {
	f := map[string]string{
		"scope":    string(v.scope),
		"base":     v.cfg.Base,
		"commit":   v.cfg.Commit,
		"file":     v.cfg.File,
		"old-file": v.cfg.OldFile,
		"focus":    v.cfg.Focus,
		"tui":      strconv.FormatBool(tui),
	}
	if v.layout != "" {
		f["layout"] = v.layout
	}
	if v.rex != nil && v.app != nil {
		f["client"] = v.rex.currentID(ctx, v.app)
	}
	return f
}

// navRestore is the state of the navigator that a restart keeps
// (NavConfig.Restore).
type navRestore struct {
	Pane     string          `json:"pane,omitempty"`
	PaneMode string          `json:"pane_mode,omitempty"`
	PaneKey  string          `json:"pane_key,omitempty"`
	PaneFile string          `json:"pane_file,omitempty"`
	Offset   int             `json:"offset,omitempty"`
	Expanded map[string]bool `json:"expanded,omitempty"`
}

// restartFlags returns the flags that start the navigator again in the
// state that it has now. It does not show itself when it starts again.
func (nv *navView) restartFlags(ctx context.Context) map[string]string {
	b, _ := json.Marshal(navRestore{
		Pane:     nv.pane,
		PaneMode: nv.paneMode,
		PaneKey:  nv.paneKey,
		PaneFile: nv.paneFile,
		Offset:   nv.offset,
		Expanded: nv.expanded,
	})
	f := map[string]string{
		"background": "true",
		"restore":    string(b),
	}
	if nv.rc != nil && nv.app != nil {
		f["client"] = nv.rc.currentID(ctx, nv.app)
	}
	return f
}

// restore applies the state of an earlier process of the navigator.
func (nv *navView) restore(s string) {
	var r navRestore
	if s == "" || json.Unmarshal([]byte(s), &r) != nil {
		return
	}
	nv.pane, nv.paneMode, nv.paneKey, nv.paneFile = r.Pane, r.PaneMode, r.PaneKey, r.PaneFile
	nv.offset = r.Offset
	for k, open := range r.Expanded {
		nv.seen[k] = true
		nv.expanded[k] = open
	}
}
