package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tomhjp/webdiff/internal/worktree"
)

// A checkout can have more than one agent session. Each session has a
// number n, from 1 to maxCheckoutSessions:
//
//   - Session 1 is "<slug>-wd", the name that webdiff used before it
//     could start more than one session for a checkout.
//   - Session n > 1 is "<slug>-wd<n>", for example "corp-fix-x-wd2".
//
// The name of session 1 always ends in "-wd", and the other names end
// in a digit. Thus two checkouts cannot get the same session name, and
// the name of session n gives back its checkout and n without doubt.
// The names use only characters that the history ids accept.
//
// Pages and requests select a session with the "n" query parameter. If
// there is no "n", they use session 1.

// webdiffSessionSuffix is the suffix of session 1 of a checkout. The
// names of the other sessions add their number after it.
const webdiffSessionSuffix = worktree.SessionSuffix

// maxCheckoutSessions is the largest number of agent sessions that one
// checkout can have.
const maxCheckoutSessions = worktree.MaxSessions

// checkoutSessionName returns the name of session n of the checkout at
// repoPath. It returns the name of session 1 if n is less than 2.
func checkoutSessionName(repoPath string, n int) string {
	name := repoSessionName(repoPath)
	if n < 2 {
		return name
	}
	return name + strconv.Itoa(n)
}

// parseSessionName splits the name of a webdiff session into the name
// of session 1 of its checkout and the session number. ok is false if
// name is not the name of a webdiff session.
func parseSessionName(name string) (primary string, n int, ok bool) {
	if strings.HasSuffix(name, webdiffSessionSuffix) {
		return name, 1, true
	}
	digits := len(name)
	for digits > 0 && name[digits-1] >= '0' && name[digits-1] <= '9' {
		digits--
	}
	num := name[digits:]
	primary = name[:digits]
	if num == "" || num[0] == '0' || !strings.HasSuffix(primary, webdiffSessionSuffix) {
		return "", 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 2 || n > maxCheckoutSessions {
		return "", 0, false
	}
	return primary, n, true
}

// isWebdiffSession reports whether name is the name of a session that
// webdiff manages. Calls of the sandbox service can only change these
// sessions.
func isWebdiffSession(name string) bool {
	_, _, ok := parseSessionName(name)
	return ok
}

// sessionNumber returns the session number in a webdiff session name,
// or 1 if name is not the name of a webdiff session.
func sessionNumber(name string) int {
	if _, n, ok := parseSessionName(name); ok {
		return n
	}
	return 1
}

// sessionGroupKey returns the name of session 1 of the checkout of a
// webdiff session, and name itself for all other sessions. The home
// page uses it to show all the sessions of a checkout together.
func sessionGroupKey(name string) string {
	if primary, _, ok := parseSessionName(name); ok {
		return primary
	}
	return name
}

// sessionTag returns the text that tells session n apart from the other
// sessions of its checkout, for example "#2". It returns "" for
// session 1.
func sessionTag(n int) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprintf("#%d", n)
}

// liveSessionNames returns the names of all running Rex sessions that
// have an agent block.
func liveSessionNames(ctx context.Context) []string {
	var names []string
	for _, s := range rexc.snapshot() {
		if s.Agent != "" {
			names = append(names, s.Label)
		}
	}
	return names
}

// checkoutSessionNames returns the names of the running sessions of the
// checkout at repoPath, ordered by session number.
func checkoutSessionNames(ctx context.Context, repoPath string) []string {
	primary := repoSessionName(repoPath)
	var out []string
	for _, name := range liveSessionNames(ctx) {
		if p, _, ok := parseSessionName(name); ok && p == primary && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return sessionNumber(a) - sessionNumber(b)
	})
	return out
}

// sessionsStarting holds the names of the sessions that a request has
// selected for a new agent but that can still be absent from Rex. Without it, two requests at the same time could select the same
// free number.
var (
	sessionsStartingMu sync.Mutex
	sessionsStarting   = map[string]bool{}
)

// reserveFreeSession selects the lowest session number of the checkout
// at repoPath that has no running session, and reserves it until the
// caller calls release.
func reserveFreeSession(ctx context.Context, repoPath string) (n int, release func(), err error) {
	live := checkoutSessionNames(ctx, repoPath)
	sessionsStartingMu.Lock()
	defer sessionsStartingMu.Unlock()
	for n := 1; n <= maxCheckoutSessions; n++ {
		name := checkoutSessionName(repoPath, n)
		if sessionsStarting[name] || slices.Contains(live, name) {
			continue
		}
		sessionsStarting[name] = true
		return n, func() {
			sessionsStartingMu.Lock()
			delete(sessionsStarting, name)
			sessionsStartingMu.Unlock()
		}, nil
	}
	return 0, nil, fmt.Errorf("this checkout already has %d agent sessions", maxCheckoutSessions)
}
