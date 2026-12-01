package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	terminal "github.com/buildkite/terminal-to-html/v3"
)

// historyRoot is the directory that holds archived agent-session
// scrollback (e.g. ~/.cache/webdiff/history). Set in main alongside the
// other cache roots.
var historyRoot string

// Session history persists the full scrollback of every *-wd agent
// session so it survives a restart, a worktree removal, or the agent
// process simply exiting — all of which otherwise lose the pane's
// scrollback for good. Each archived *instance* is the pair of a
// session name and its creation time, so a restart (which
// gives the new session a fresh creation time) starts a new entry
// rather than overwriting the old one. An instance is two flat files
// keyed by a deterministic id `<created>-<session>`:
//
//   <id>.json — small metadata (repo, branch, timestamps)
//   <id>.ansi — the raw `capture-pane -e` scrollback
//
// Making the id deterministic means a session that outlives a webdiff
// restart maps back to the same files (update, not duplicate), and the
// listing can read just the tiny .json files.

// historyMeta is the per-instance metadata written as <id>.json.
//
// Live means "this session was running as of the last capture and hasn't
// been deliberately ended." It's set on every capture and cleared only at
// the explicit teardown points (restart, worktree removal, "forget"), so a
// session that disappears for an implicit reason — machine reboot, tmux
// dying, the agent process exiting — stays flagged and can be surfaced on
// the home page after the fact. Deliberately a positive flag: archives
// written before it existed unmarshal to false, so they're never resurrected
// as sticky rows and no migration is needed.
type historyMeta struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	Kind    string `json:"kind"`    // "repos" or "worktrees" ("" if unresolved)
	Name    string `json:"name"`    // repo / worktree URL slug
	Branch  string `json:"branch"`  // git branch at first capture ("" if unknown)
	Started int64  `json:"started"` // session creation time, unix seconds
	Updated int64  `json:"updated"` // unix seconds of the last capture
	Live    bool   `json:"live"`
	// PiSession is the ID of the Pi session that ran in this instance,
	// or "" for another agent or an archive from before webdiff chose
	// the IDs. See pi_session.go.
	PiSession string `json:"piSession,omitempty"`
}

const historySnapInterval = 2 * time.Second

// historyLastSnap throttles per-id captures so a session producing a
// steady stream of output doesn't rewrite its (potentially large)
// scrollback file on every watcher tick. Losing this map on restart is
// harmless — it just means the next capture isn't throttled.
//
// historyMu also serialises the read-modify-write of <id>.json. Two
// captures for one id can overlap — force=true bypasses the throttle, so
// the watcher's turn-end capture can race handlePaneKill's — and an
// unsynchronised RMW would let a capture that read the file before a
// clear write the stale Live=true back afterwards.
var (
	historyMu       sync.Mutex
	historyLastSnap = map[string]time.Time{}
)

var historySessionRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// historyID builds the deterministic instance id from a session name
// and its tmux creation time. Session names come from repoSessionName
// (already restricted to safe chars) but we sanitise defensively so the
// id is always a single safe path component.
func historyID(created int64, session string) string {
	s := historySessionRE.ReplaceAllString(session, "-")
	return fmt.Sprintf("%d-%s", created, s)
}

// historyIDRE gates the id taken from the URL: a numeric created prefix
// then the sanitised session. No "/" means it can never escape
// historyRoot when joined into a filename.
var historyIDRE = regexp.MustCompile(`^[0-9]+-[A-Za-z0-9._-]+$`)

// captureHistory snapshots the full scrollback of a live *-wd session
// to its instance files. Throttled per-id unless force is set (used at
// turn-end and at the explicit kill points so the final state is always
// archived). A no-op when the capture is empty or tmux can't be reached.
func captureHistory(ctx context.Context, session string, created int64, force bool) {
	if historyRoot == "" || session == "" || created == 0 {
		return
	}
	id := historyID(created, session)

	historyMu.Lock()
	last, seen := historyLastSnap[id]
	if !force && seen && time.Since(last) < historySnapInterval {
		historyMu.Unlock()
		return
	}
	historyMu.Unlock()

	// The capture keeps ANSI colour and starts at the top of the
	// scrollback, so we archive everything the pane has produced, not
	// just the visible area. Unlike handlePaneStream's capped live
	// capture, the archive must stay complete — it's the durable record
	// the history page serves after the session is gone.
	out, err := captureScrollback(ctx, session)
	if err != nil {
		return
	}
	scrollback := strings.TrimRight(out, "\n")
	if scrollback == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(historyRoot, id+".ansi"), []byte(scrollback), 0600); err != nil {
		return
	}
	writeHistoryMeta(id, session, created)

	historyMu.Lock()
	historyLastSnap[id] = time.Now()
	historyMu.Unlock()
}

// writeHistoryMeta creates the <id>.json on first capture (resolving the
// repo/branch once) and otherwise just bumps the Updated timestamp,
// leaving Started and the resolved repo identity untouched.
//
// Live is set on every capture, but only for instances that resolve to a
// managed repo or worktree: an unresolved session (someone's hand-rolled
// `tmux new -s foo-wd`) has no ref to resume into, so flagging it would
// only produce a permanent home-page row with nothing to act on.
func writeHistoryMeta(id, session string, created int64) {
	historyMu.Lock()
	defer historyMu.Unlock()

	metaPath := filepath.Join(historyRoot, id+".json")
	now := time.Now().Unix()
	if b, err := os.ReadFile(metaPath); err == nil {
		var m historyMeta
		if json.Unmarshal(b, &m) == nil {
			m.Updated = now
			m.Live = m.Kind != ""
			writeMetaFile(metaPath, m)
			return
		}
	}
	writeMetaFile(metaPath, newHistoryMeta(id, session, created, now))
}

// newHistoryMeta returns the metadata for an instance that has none yet.
func newHistoryMeta(id, session string, created, now int64) historyMeta {
	// The fallback Name works out to the same thing sessionRepoRef would
	// have returned, but only because session names are the flat slug
	// plus "-wd" and the session number — see worktreeSlug and
	// checkoutSessionName.
	m := historyMeta{
		ID:      id,
		Session: session,
		Started: created,
		Updated: now,
		Name:    strings.TrimSuffix(sessionGroupKey(session), webdiffSessionSuffix),
	}
	if ref, ok := sessionRepoRef(session); ok {
		m.Kind = ref.kind
		m.Name = ref.name
		m.Branch = currentBranch(ref.abs)
		m.Live = true
	}
	return m
}

// recordPiSession records which Pi session runs in the live session
// named session. webdiff calls it when it starts the agent, before the
// first capture, so the metadata can exist before the .ansi file does.
// The record must not wait for a capture: if webdiff restarts first, it
// can't learn the ID again, because Rex doesn't report a program's
// arguments.
func recordPiSession(ctx context.Context, session, piSession string) {
	if historyRoot == "" || !isWebdiffSession(session) || !piSessionIDRE.MatchString(piSession) {
		return
	}
	created, ok := sessionCreated(ctx, session)
	if !ok {
		return
	}
	setHistoryPiSession(historyID(created, session), session, created, piSession)
}

// setHistoryPiSession sets PiSession in the metadata of instance id, and
// makes the metadata if it doesn't exist.
func setHistoryPiSession(id, session string, created int64, piSession string) {
	historyMu.Lock()
	defer historyMu.Unlock()
	metaPath := filepath.Join(historyRoot, id+".json")
	var m historyMeta
	if b, err := os.ReadFile(metaPath); err != nil || json.Unmarshal(b, &m) != nil {
		m = newHistoryMeta(id, session, created, time.Now().Unix())
	}
	m.PiSession = piSession
	writeMetaFile(metaPath, m)
}

// readHistoryANSI returns the archived scrollback of an instance. An
// instance whose agent was recorded but not captured yet has no .ansi
// file, and its scrollback is empty.
func readHistoryANSI(id string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(historyRoot, id+".ansi"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// writeMetaFile writes <id>.json via a temp file and rename so a reader
// (or a crash) never sees a half-written meta. Callers hold historyMu.
func writeMetaFile(metaPath string, m historyMeta) {
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	tmp := metaPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return
	}
	if err := os.Rename(tmp, metaPath); err != nil {
		_ = os.Remove(tmp)
	}
}

// setHistoryLive updates the Live flag on an existing archive. Used to
// mark a session deliberately ended (restart, worktree removal, "forget")
// so it doesn't linger on the home page as something to resume.
//
// The id reaches us from a request body, so it's gated by historyIDRE
// exactly as the URL path is — this function joins it into a filename and
// truncate-writes it. A missing archive is a no-op rather than a create:
// otherwise a bogus id would mint a meta with no .ansi beside it, which
// would then show up in every history listing and 404 on click.
func setHistoryLive(id string, live bool) error {
	if historyRoot == "" {
		return errors.New("no history root")
	}
	if !historyIDRE.MatchString(id) {
		return errors.New("bad history id")
	}
	historyMu.Lock()
	defer historyMu.Unlock()

	metaPath := filepath.Join(historyRoot, id+".json")
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	var m historyMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	m.Live = live
	writeMetaFile(metaPath, m)
	return nil
}

// clearSessionLive clears the Live flag on the newest archive for a
// session name. The explicit-teardown paths know the session they're
// killing but not its instance id — and can't always learn it, since
// snapshotSessionHistory returns "" when tmux is already unreachable,
// which is exactly the case where the session died on its own before the
// user got around to tearing it down.
func clearSessionLive(session string) {
	if m, ok := newestArchive(session); ok {
		_ = setHistoryLive(m.ID, false)
	}
}

// clearCheckoutSessionsLive clears the Live flag on the newest archive
// of every session of the checkout at repoPath, running or not.
func clearCheckoutSessionsLive(repoPath string) {
	primary := repoSessionName(repoPath)
	for session := range newestArchiveIDs() {
		if p, _, ok := parseSessionName(session); ok && p == primary {
			clearSessionLive(session)
		}
	}
}

// sessionRepoRef resolves a webdiff session name back to the repo or
// worktree it was spawned for, by the same managed-ref scan paneRepoURL
// uses. ok=false when nothing currently managed matches (e.g. the
// worktree was removed) — the caller then falls back to a name derived
// from the session.
func sessionRepoRef(session string) (repoRef, bool) {
	primary, _, ok := parseSessionName(session)
	if !ok {
		return repoRef{}, false
	}
	for _, ref := range allManagedRefs() {
		if repoSessionName(ref.abs) == primary {
			return ref, true
		}
	}
	return repoRef{}, false
}

// snapshotSessionHistory force-archives a session's current scrollback.
// Called from the restart and worktree-remove handlers just before the
// session is killed, so output produced since the last throttled
// watcher snapshot isn't lost. Returns the archived instance id (for
// building a /history/<id> reference) or "" when the session isn't
// webdiff-managed or tmux can't be reached.
func snapshotSessionHistory(ctx context.Context, session string) string {
	if !isWebdiffSession(session) {
		return ""
	}
	created, ok := sessionCreated(ctx, session)
	if !ok {
		return ""
	}
	captureHistory(ctx, session, created, true)
	return historyID(created, session)
}

// newestArchiveIDs maps each archived session name to the id of its most
// recent instance, derived from the <created>-<session>.json filenames
// alone. Reading names rather than file contents keeps the callers off the
// "unmarshal every archive" path — there are a few hundred .json files and
// the home page hits this on every render.
func newestArchiveIDs() map[string]string {
	if historyRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(historyRoot)
	if err != nil {
		return nil
	}
	newestID := map[string]string{}
	newestAt := map[string]int64{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !historyIDRE.MatchString(id) {
			continue
		}
		createdStr, session, ok := strings.Cut(id, "-")
		if !ok {
			continue
		}
		created, err := strconv.ParseInt(createdStr, 10, 64)
		if err != nil {
			continue
		}
		if at, seen := newestAt[session]; !seen || created > at {
			newestAt[session] = created
			newestID[session] = id
		}
	}
	return newestID
}

// readHistoryMeta loads one archive's metadata by id.
func readHistoryMeta(id string) (historyMeta, bool) {
	if historyRoot == "" {
		return historyMeta{}, false
	}
	b, err := os.ReadFile(filepath.Join(historyRoot, id+".json"))
	if err != nil {
		return historyMeta{}, false
	}
	var m historyMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return historyMeta{}, false
	}
	return m, true
}

// newestArchive returns the most recent archived instance of a session.
func newestArchive(session string) (historyMeta, bool) {
	id, ok := newestArchiveIDs()[historySessionRE.ReplaceAllString(session, "-")]
	if !ok {
		return historyMeta{}, false
	}
	return readHistoryMeta(id)
}

// stoppedSessions returns the archives of sessions that were running when
// we last saw them but aren't in tmux now — what a machine restart leaves
// behind. liveNames holds the session names currently in tmux.
//
// Only the newest instance per session name is considered, and the Live
// filter is applied after that narrowing rather than before. Filtering
// first would mean clearing the flag on a session's newest archive
// promotes its previous sticky archive into the listing, so "forget" would
// appear not to have worked. This way an explicit teardown also buries any
// older stale entries for the same name.
func stoppedSessions(liveNames map[string]bool) []historyMeta {
	var out []historyMeta
	for session, id := range newestArchiveIDs() {
		if liveNames[session] {
			continue
		}
		m, ok := readHistoryMeta(id)
		if !ok || !m.Live {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Updated != out[j].Updated {
			return out[i].Updated > out[j].Updated
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// handleHistoryForget drops one archive's sticky flag so it stops being
// offered as a session to resume. The scrollback itself is kept — it stays
// readable under /history/ — because "I'm done with this" isn't "destroy
// the record of it".
func handleHistoryForget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := setHistoryLive(req.ID, false); err != nil {
		http.Error(w, "unknown history entry", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listHistory reads every <id>.json under historyRoot and returns the
// metadata sorted newest-first.
func listHistory() []historyMeta {
	if historyRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(historyRoot)
	if err != nil {
		return nil
	}
	var metas []historyMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(historyRoot, e.Name()))
		if err != nil {
			continue
		}
		var m historyMeta
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		metas = append(metas, m)
	}
	sort.Slice(metas, func(i, j int) bool {
		if metas[i].Started != metas[j].Started {
			return metas[i].Started > metas[j].Started
		}
		return metas[i].ID > metas[j].ID
	})
	return metas
}

// handleHistory serves the history list at /history/ and a single
// archived session at /history/<id>. Mounted as a prefix handler.
func handleHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/history"), "/")
	if id == "" {
		q := r.URL.Query()
		renderHistoryList(w, q.Get("kind"), q.Get("name"))
		return
	}
	// A ".txt" suffix selects the agent-friendly plain-text rendering
	// (ANSI stripped) instead of the styled HTML view.
	plain := strings.HasSuffix(id, ".txt")
	if plain {
		id = strings.TrimSuffix(id, ".txt")
	}
	if !historyIDRE.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	if plain {
		renderHistoryText(w, id)
		return
	}
	renderHistoryEntry(w, r.Context(), id)
}

// renderHistoryText serves one archived session as plain text with the
// terminal escape sequences stripped — the format an agent is handed in
// a later session. It runs the same terminal-to-html screen the HTML
// view uses, then reduces each line to its visible text via htmlText,
// so every escape sequence is interpreted (not regex-stripped) and the
// output matches the rendered view exactly.
func renderHistoryText(w http.ResponseWriter, id string) {
	b, err := os.ReadFile(filepath.Join(historyRoot, id+".json"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var m historyMeta
	if err := json.Unmarshal(b, &m); err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ansi, err := readHistoryANSI(id)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	screen, _ := terminal.NewScreen()
	screen.Write(ansi)
	rendered := strings.TrimRight(screen.AsHTML(), "\n")

	var out strings.Builder
	fmt.Fprintf(&out, "# session %s", m.Name)
	if m.Branch != "" {
		fmt.Fprintf(&out, " (%s)", m.Branch)
	}
	fmt.Fprintf(&out, " — started %s\n", time.Unix(m.Started, 0).Format("2006-01-02 15:04"))
	out.WriteString("# tmux scrollback, ANSI stripped\n\n")
	for _, line := range strings.Split(rendered, "\n") {
		out.WriteString(htmlText(line))
		out.WriteByte('\n')
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(out.String()))
}

// historyListURL is the /history/ listing for one repo or worktree. The
// stream page's "session history" button links to it.
func historyListURL(kind, name string) string {
	return "/history/?" + url.Values{
		"kind": {kind},
		"name": {name},
	}.Encode()
}

// renderHistoryList renders the newest-first listing. The chronological
// anchor (start time) is the row's main label; the repo and branch the
// session was on sit at the end of the row.
//
// When kind and name are set, the list shows only the sessions of that
// repo or worktree. A worktree rename changes its name, so sessions from
// before the rename are only in the full list.
func renderHistoryList(w http.ResponseWriter, kind, name string) {
	filtered := (kind == "repos" || kind == "worktrees") && name != ""
	metas := listHistory()
	if filtered {
		metas = slices.DeleteFunc(metas, func(m historyMeta) bool {
			return m.Kind != kind || m.Name != name
		})
	}

	var body strings.Builder
	body.WriteString(`<div class="page-heading"><div class="page-heading-row">`)
	body.WriteString(`<span class="branch">session history</span>`)
	if filtered {
		fmt.Fprintf(&body, `<span class="head-meta"><span class="head-branch">%s</span></span>`,
			template.HTMLEscapeString(name))
	}
	body.WriteString(`</div><div class="page-heading-row page-heading-row-scroll"><div class="header-buttons">`)
	body.WriteString(`<a class="toggle" href="/">home</a>`)
	if filtered {
		body.WriteString(`<a class="toggle" href="/history/" title="sessions of all repos and worktrees">all sessions</a>`)
	}
	body.WriteString(`</div></div></div>`)

	body.WriteString(`<div class="dir-list">`)
	now := time.Now()
	for _, m := range metas {
		href := "/history/" + m.ID
		when := time.Unix(m.Started, 0).Format("2006-01-02 15:04")
		fmt.Fprintf(&body, `<a class="dir-row" href="%s"><span class="dir-name">%s</span>`,
			template.HTMLEscapeString(href), template.HTMLEscapeString(when))
		fmt.Fprintf(&body, `<span class="dir-stats">%s</span>`,
			template.HTMLEscapeString(formatLastUsed(m.Updated, now)))
		fmt.Fprintf(&body, `<span class="dir-parent">%s</span>`, template.HTMLEscapeString(m.Name))
		fmt.Fprintf(&body, `<span class="dir-branch">%s</span>`, template.HTMLEscapeString(m.Branch))
		body.WriteString(`</a>`)
	}
	body.WriteString(`</div>`)
	if len(metas) == 0 {
		body.WriteString(`<p class="empty">No session history yet.</p>`)
	}
	writePage(w, nil, body.String())
}

// renderHistoryEntry renders one archived session's scrollback, using
// the same terminal-to-html → per-line span path the live stream view
// uses so the existing .term-container CSS lays it out. Sticky archives
// (see historyMeta.Live) also get resume / forget actions in the chrome.
func renderHistoryEntry(w http.ResponseWriter, ctx context.Context, id string) {
	b, err := os.ReadFile(filepath.Join(historyRoot, id+".json"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var m historyMeta
	if err := json.Unmarshal(b, &m); err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ansi, err := readHistoryANSI(id)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	var body strings.Builder
	body.WriteString(`<div class="page-heading"><div class="page-heading-row">`)
	fmt.Fprintf(&body, `<span class="branch">%s</span>`, template.HTMLEscapeString(m.Name))
	body.WriteString(`<span class="head-meta">`)
	if m.Branch != "" {
		fmt.Fprintf(&body, `<span class="head-branch">%s</span>`, template.HTMLEscapeString(m.Branch))
	}
	fmt.Fprintf(&body, `<span class="stats">%s</span>`,
		template.HTMLEscapeString(time.Unix(m.Started, 0).Format("2006-01-02 15:04")))
	body.WriteString(`</span></div>`)
	body.WriteString(`<div class="page-heading-row page-heading-row-scroll"><div class="header-buttons">`)
	body.WriteString(`<a class="toggle" href="/">home</a>`)
	body.WriteString(`<a class="toggle" href="/history/">history</a>`)
	// Resume and forget only make sense for an archive we still consider
	// sticky, and only while its session isn't running again — a live
	// session re-sets the flag on its next capture, so forget would
	// silently undo itself and resume would spawn nothing new.
	if m.Live && !sessionExists(ctx, m.Session) {
		// Resume needs somewhere to start the agent: the ref has to still
		// exist on disk, which it won't for a worktree that's been removed.
		if m.Kind != "" {
			if ref, ok := resolveRepoRef("/" + m.Kind + "/" + m.Name + "/"); ok && isGitRepo(ref.abs) && m.PiSession != "" {
				// Pi continues the conversation from its session file, so
				// there is no scrollback to paste.
				fmt.Fprintf(&body, `<a class="toggle" id="history-continue-btn" href="%s" title="continue this pi conversation in a new session">resume</a>`,
					template.HTMLEscapeString("/agent"+ref.url+"?"+url.Values{"resume": {m.ID}}.Encode()))
			} else if ok && isGitRepo(ref.abs) {
				fmt.Fprintf(&body, `<button class="toggle" type="button" id="history-resume-btn" data-agent-url="%s" data-history-url="%s" title="start a new %s session for this repo">resume</button>`,
					template.HTMLEscapeString("/agent"+ref.url+sessionQuery(sessionNumber(m.Session), "")),
					template.HTMLEscapeString("/history/"+m.ID+".txt"),
					template.HTMLEscapeString(agentName))
			}
		}
		fmt.Fprintf(&body, `<button class="toggle danger" type="button" id="history-forget-btn" data-id="%s" title="stop offering this session on the home page">forget</button>`,
			template.HTMLEscapeString(m.ID))
	}
	body.WriteString(`</div></div></div>`)

	screen, _ := terminal.NewScreen()
	screen.Write(ansi)
	rendered := rewriteFileHrefs(strings.TrimRight(screen.AsHTML(), "\n"))
	body.WriteString(`<div class="term-container"><div class="term-inner">`)
	if rendered != "" {
		for _, line := range strings.Split(rendered, "\n") {
			body.WriteString(`<span class="line">`)
			body.WriteString(line)
			body.WriteString(`</span>`)
		}
	}
	body.WriteString(`</div></div>`)
	writePage(w, nil, body.String())
}
