package web

import (
	"net/http"
	"strconv"
	"strings"

	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// The diff page of a checkout, as the diff page of the webdiff of
// today. The selection of the changes is on wdd (SaveSelection), so
// that all clients show the same selection. The page URL has no
// selection: ?commit= selects the commit view, ?context=full the full
// context, and ?n= the agent session.

// commitMessagesID is the id of the "commit messages" section.
const commitMessagesID = "commit-messages"

func (s *Server) diff(w http.ResponseWriter, r *http.Request) {
	kind, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	ref, ok := checkoutRef(kind, r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	n, ok := sessionNumber(q)
	if !ok {
		http.Error(w, "bad session number", http.StatusBadRequest)
		return
	}
	req := &hubv1.GetDiffRequest{
		Ref:         ref,
		FullContext: q.Get("context") == "full",
		N:           n,
		Agent:       q.Get("agent"),
	}
	if c := q.Get("commit"); c != "" {
		req.View = &hubv1.GetDiffRequest_CommitSha{
			CommitSha: c,
		}
	}
	if c, err := strconv.Atoi(q.Get("cols")); err == nil && c > 0 {
		req.Columns = int32(c)
	}
	// ?file= returns only the lines of one file of the selection. The
	// page uses it to load the diff of a generated file. The other
	// parameters are those of the page, so the diff is the same.
	if q.Has("file") {
		req.File = q.Get("file")
	}
	resp, err := call(r.Context(), s.hub.GetDiff, req)
	if err != nil {
		fail(w, err)
		return
	}
	v := resp.GetDiff()
	if req.File != "" {
		var b hb
		for _, f := range v.GetFiles() {
			for _, l := range f.GetLines() {
				writeDiffLine(&b, f.GetPath(), l)
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(b.String()))
		return
	}
	t := v.GetSession()
	agent := t.GetAgent()
	u := refURL(ref)

	var agentHref, agentClass, agentTitle string
	if t.GetRunning() {
		agentHref = "/stream" + u + sessionQuery(n, "")
		agentClass = "toggle"
		agentTitle = "open the running " + agent + " session for this repo"
	} else {
		agentHref = "/agent" + u + sessionQuery(n, q.Get("agent"))
		agentClass = "toggle add-comment-btn"
		agentTitle = "start a " + agent + " session for this repo"
	}

	var b hb
	b.raw(`<div class="page-heading">`)
	writeHeadingTitleRow(&b, v.GetHeading(), summaryHTML(v.GetHeading().GetStats()))
	b.raw(`<div class="page-heading-row diff-toolbar"><div class="header-buttons">`)
	b.raw(`<a class="toggle" href="/">home</a>`)
	b.f(`<a class="%s" id="agent-btn" href="%s" title="%s">%s</a>`, agentClass, agentHref, agentTitle, t.GetLabel())
	b.raw(`<button class="toggle" type="button" id="diff-more-toggle" aria-expanded="false" aria-controls="diff-more-menu">more &#x25be;</button>`)
	b.raw(`<div class="diff-more-menu" id="diff-more-menu" hidden>`)
	b.raw(`<button class="toggle add-comment-btn" type="button" id="wt-new-btn" title="create a worktree from this checkout">+ worktree</button>`)
	b.f(`<a class="toggle add-comment-btn" id="new-agent-btn" href="%s" title="start a new %s session in this checkout">+ agent</a>`, newAgentURL(ref, agent), agent)
	writeOtherSessionLinks(&b, ref, n, v.GetOtherSessions())
	b.f(`<a class="toggle" href="%s" title="browse repo files">files</a>`, fileURL(ref, ""))
	if ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		writeRenameButton(&b, ref, v.GetHeading().GetBranch())
	}
	if len(v.GetFiles()) > 0 {
		label := "full context"
		if v.GetFullContext() {
			label = "diff only"
		}
		b.f(`<button class="toggle" type="button" id="toggle-context" data-full="%t">%s</button>`, v.GetFullContext(), label)
	}
	b.raw(`</div></div>`)

	b.raw(`<div class="diff-right"><div class="header-buttons diff-primary">`)
	writeDiffPicker(&b, v, ref, n)
	if len(v.GetFiles()) > 0 {
		b.raw(`<button class="toggle icon-btn" type="button" id="toggle-all" title="expand all" aria-label="expand all"><svg class="icon" aria-hidden="true"><use href="#icon-expand-all"/></svg></button>`)
	}
	b.raw(`</div>`)
	if ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		b.f(`<button class="toggle danger diff-remove" type="button" id="wt-remove-btn" data-name="%s" title="remove this worktree">remove</button>`, ref.GetName())
	}
	b.raw(`</div></div>`)
	writeWorktreeCreateRow(&b, ref, v.GetBranchPrefix())
	b.raw(`</div>`)

	// The send button opens the comments modal. Its data tells app.js
	// the checkout, the session, and the HEAD of the view.
	b.f(`<div class="send-bar"><button class="toggle send-btn" type="button" id="send-comments" data-session-n="%d" data-kind="%s" data-name="%s" data-head="%s">send to %s (<span class="send-count">0</span>)</button></div>`,
		n, kindSegment(ref), ref.GetName(), v.GetHeadSha(), t.GetLabel())

	if v.GetSelectionReset() != "" {
		b.f(`<p class="selection-reset">The selected changes cannot be shown, so all changes are shown. %s</p>`, v.GetSelectionReset())
	}

	hasMsgs := len(v.GetCommitMessages()) > 0 || v.GetWorkingEntry()
	emptyMsg := v.GetEmptyMessage()
	if emptyMsg == "" {
		emptyMsg = "No changes selected, or the selected changes are empty."
	}
	if len(v.GetFiles()) == 0 && !hasMsgs {
		b.f(`<p class="empty">%s</p>`, emptyMsg)
		s.page(w, b.String(), agent)
		return
	}

	// app.js matches the pills to the <details> sections by their
	// order, so the pill of the commit messages is first, as is its
	// section.
	b.raw(`<nav class="pillbar">`)
	if hasMsgs {
		b.f(`<a class="pill" href="#%s">commits</a>`, commitMessagesID)
	}
	for _, f := range v.GetFiles() {
		name := f.GetPath()
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		b.f(`<a class="pill" href="#file-%s">%s</a>`, fileSlug(f.GetPath()), name)
	}
	b.raw(`</nav>`)
	if hasMsgs {
		writeCommitMessages(&b, v, ref, n)
	}
	if len(v.GetFiles()) == 0 || v.GetEmptyMessage() != "" {
		b.f(`<p class="empty">%s</p>`, emptyMsg)
	}
	for _, f := range v.GetFiles() {
		writeFileDiff(&b, f)
	}
	s.page(w, b.String(), agent)
}

// fileSlug is the id of the section of a file. It loses information, so
// app.js finds a section by its data-file, not by its id.
func fileSlug(p string) string {
	return strings.NewReplacer("/", "-", ".", "-").Replace(p)
}

// writeHeadingTitleRow writes the first row of the heading of the diff
// and stream pages: the title, and the branch, the pull request, and
// the stats.
func writeHeadingTitleRow(b *hb, h *hubv1.Heading, stats safe) {
	b.raw(`<div class="page-heading-row"><span class="branch">`)
	writeTitle(b, h.GetTitle(), h.GetDisplayPath())
	b.raw(`</span><span class="head-meta">`)
	writeHeadMeta(b, h, stats)
	b.raw(`</span></div>`)
}

// writeHeadMeta writes the contents of .head-meta. app.js makes the same
// contents when the stream page gets a new heading (headMeta).
func writeHeadMeta(b *hb, h *hubv1.Heading, stats safe) {
	b.f(`<span class="head-branch">%s</span>`, h.GetBranch())
	writePRBadge(b, h.GetPullRequest(), false)
	b.raw(stats)
}

func writeRenameButton(b *hb, ref *hubv1.CheckoutRef, branch string) {
	b.f(`<button class="toggle" type="button" id="wt-rename-btn" data-name="%s" data-branch="%s" title="rename this worktree and branch">rename</button>`, ref.GetName(), branch)
}

// writeOtherSessionLinks writes a link to the stream page of each other
// running session of the checkout.
func writeOtherSessionLinks(b *hb, ref *hubv1.CheckoutRef, current int32, sessions []*hubv1.SessionRow) {
	for _, sr := range sessions {
		if sr.GetN() == current || sr.GetN() < 1 {
			continue
		}
		label := sr.GetAgent()
		if sr.GetTag() != "" {
			label = strings.TrimSpace(label + " " + sr.GetTag())
		}
		b.f(`<a class="toggle other-session" href="%s" title="open agent session %d of this checkout">%s</a>`,
			"/stream"+refURL(ref)+sessionQuery(sr.GetN(), ""), sr.GetN(), label)
	}
}

// writeWorktreeCreateRow writes the form of "+ worktree". It is hidden
// until the button is clicked.
func writeWorktreeCreateRow(b *hb, ref *hubv1.CheckoutRef, prefix string) {
	b.f(`<div class="page-heading-row wt-create-row" id="wt-create-row" data-repo="%s" data-kind="%s" hidden>`, ref.GetName(), kindSegment(ref))
	b.f(`<input type="text" id="wt-branch" class="wt-branch-input" value="%s" placeholder="branch name (e.g. tongue/foo)" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false">`, prefix)
	checked := safe("")
	if ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_REPO {
		checked = " checked"
	}
	b.f(`<label class="wt-from-main"><input type="checkbox" id="wt-from-main"%s> from main (otherwise this HEAD)</label>`, checked)
	b.raw(`<button type="button" class="toggle send-btn wt-create-submit" id="wt-create-submit">create</button>`)
	b.raw(`<button type="button" class="toggle wt-create-cancel" id="wt-create-cancel">cancel</button>`)
	b.raw(`</div>`)
}

// writeDiffPicker writes the "changes" menu. app.js saves the selection
// on wdd.
func writeDiffPicker(b *hb, v *hubv1.DiffView, ref *hubv1.CheckoutRef, n int32) {
	count := 0
	for _, c := range v.GetChoices() {
		if c.GetSelected() && c.GetEnabled() {
			count++
		}
	}
	var attrs safe
	if v.GetSelectionReset() != "" {
		attrs += ` data-reset="1"`
	}
	if v.GetCommitSha() != "" {
		attrs += ` data-commit="1"`
	}
	b.f(`<div class="diff-picker" id="diff-picker"%s>`, attrs)
	b.f(`<button class="toggle" type="button" id="diff-picker-toggle" aria-expanded="false" aria-controls="diff-picker-menu">changes (%d)</button><div class="diff-picker-menu" id="diff-picker-menu" hidden>`, count)
	for _, c := range v.GetChoices() {
		var a safe
		if c.GetSelected() && c.GetEnabled() {
			a = " checked"
		}
		label := c.GetLabel()
		if !c.GetEnabled() {
			a += " disabled"
			label += " (no changes)"
		}
		var cls safe
		if c.GetCurrent() {
			cls = ` class="diff-picker-current"`
		}
		b.f(`<label%s><input type="checkbox" value="%s"%s> `, cls, c.GetId(), a)
		if c.GetId() != "working" {
			b.f(`<a class="diff-picker-label" href="%s" title="view this commit">%s</a>`, commitViewURL(ref, n, c.GetId()), label)
		} else {
			b.f(`<span class="diff-picker-label">%s</span>`, label)
		}
		if st := c.GetSummary(); st.GetInsertions() > 0 || st.GetDeletions() > 0 {
			b.raw(`<span class="diff-picker-stat">`)
			if st.GetInsertions() > 0 {
				b.f(`<span class="stats-ins" data-stat="+%d"></span>`, st.GetInsertions())
			}
			if st.GetDeletions() > 0 {
				b.f(`<span class="stats-del" data-stat="-%d"></span>`, st.GetDeletions())
			}
			b.raw(`</span>`)
		}
		b.raw(`</label>`)
	}
	b.raw(`<div class="header-buttons"><button class="toggle" type="button" id="diff-picker-all">all</button><button class="toggle" type="button" id="diff-picker-none">none</button><button class="toggle send-btn" type="button" id="diff-picker-apply">apply</button></div></div></div>`)
}

// writeCommitMessages writes the "commit messages" section: the id,
// author, date, and message of each selected commit, with an edit
// button, then the entry of the working tree.
func writeCommitMessages(b *hb, v *hubv1.DiffView, ref *hubv1.CheckoutRef, n int32) {
	msgs := v.GetCommitMessages()
	noun := "commits"
	if len(msgs) == 1 {
		noun = "commit"
	}
	b.f(`<details id="%s" open><summary><span class="filename">commit messages</span><span class="filestats"><span class="stats-files">%d %s</span></span></summary>`,
		safe(commitMessagesID), len(msgs), noun)
	b.f(`<div class="commit-messages" data-kind="%s" data-name="%s" data-head="%s" data-snapshot="%s">`,
		kindSegment(ref), ref.GetName(), v.GetHeadSha(), v.GetSnapshotSha())
	for _, m := range msgs {
		b.raw(`<div class="commit-view">`)
		b.f(`<div class="commit-meta"><a class="commit-sha" href="%s" title="view commit %s">%s</a><span>%s</span><span>%s</span>`,
			commitViewURL(ref, n, m.GetSha()), m.GetSha(), m.GetSha()[:min(12, len(m.GetSha()))], m.GetAuthor(),
			m.GetDate().AsTime().Local().Format("2006-01-02 15:04"))
		if m.GetEditable() {
			b.f(`<button class="toggle commit-edit" type="button" data-commit="%s" title="edit the message; the commits after it get new ids">edit</button>`, m.GetSha())
		}
		b.raw(`</div>`)
		b.f(`<pre class="commit-message">%s</pre>`, m.GetBody())
		b.raw(`</div>`)
	}
	if v.GetWorkingEntry() {
		b.raw(`<div class="commit-view commit-view-working">`)
		b.raw(`<div class="commit-meta"><span class="commit-sha">working tree</span><span>not committed</span>`)
		b.raw(`<button class="toggle commit-edit" type="button" data-commit="working" title="write a message and commit the working tree">edit</button></div>`)
		b.raw(`<pre class="commit-message"></pre>`)
		b.raw(`</div>`)
	}
	b.raw(`</div></details>`)
}

// writeFileDiff writes the section of one file: the heading, the line
// counts, and the lines. Each source line has data-file and its line
// numbers, for the review comments. The first decoration line is the
// anchor of a comment on the whole file.
func writeFileDiff(b *hb, f *hubv1.FileDiff) {
	var gen safe
	if f.GetGenerated() {
		gen = ` data-generated="1"`
	}
	b.f(`<details id="file-%s" data-file="%s"%s open><summary><span class="filename">%s</span>`, fileSlug(f.GetPath()), f.GetPath(), gen, f.GetHeading())
	b.raw(`<span class="filestats">`)
	if f.GetGenerated() {
		b.raw(`<span class="stats-files">generated</span> `)
	}
	switch {
	case f.GetBinary():
		b.raw(`<span class="stats-files">binary</span>`)
	default:
		b.f(`<span class="stats-ins" data-stat="+%d"></span> <span class="stats-del" data-stat="-%d"></span>`, f.GetAdded(), f.GetRemoved())
	}
	b.raw(`</span></summary><div class="term-container"><div class="term-inner">`)
	if f.GetGenerated() {
		// The button loads the lines with ?file=.
		b.raw(`<span class="line generated-diff">Generated file. The diff is not loaded. <button class="toggle generated-load" type="button">load diff</button></span>`)
	}
	for _, l := range f.GetLines() {
		writeDiffLine(b, f.GetPath(), l)
	}
	b.raw(`</div></div></details>`)
}

func writeDiffLine(b *hb, file string, l *hubv1.DiffLine) {
	switch l.GetKind() {
	case hubv1.DiffLineKind_DIFF_LINE_KIND_FILE_ANCHOR:
		b.f(`<span class="line line-file-anchor" data-file-comment="%s" title="comment on this whole file">`, file)
		writeLine(b, l.GetCode())
		b.raw(`</span>`)
		return
	case hubv1.DiffLineKind_DIFF_LINE_KIND_DECORATION, hubv1.DiffLineKind_DIFF_LINE_KIND_UNSPECIFIED:
		b.raw(`<span class="line">`)
		writeLine(b, l.GetCode())
		b.raw(`</span>`)
		return
	}
	cls := "line"
	switch l.GetKind() {
	case hubv1.DiffLineKind_DIFF_LINE_KIND_ADD:
		cls += " line-add"
	case hubv1.DiffLineKind_DIFF_LINE_KIND_DELETE:
		cls += " line-del"
	}
	var attrs hb
	attrs.f(` data-file="%s"`, file)
	if l.GetOldLine() > 0 {
		attrs.f(` data-old-line="%d"`, l.GetOldLine())
	}
	if l.GetNewLine() > 0 {
		attrs.f(` data-new-line="%d"`, l.GetNewLine())
	}
	if len(l.GetGutter().GetRuns()) == 0 && l.GetKind() == hubv1.DiffLineKind_DIFF_LINE_KIND_CONTEXT {
		b.f(`<span class="%s"%s>`, cls, safe(attrs.String()))
		writeLine(b, l.GetCode())
		b.raw(`</span>`)
		return
	}
	b.f(`<span class="%s"%s><span class="line-prefix line-gutter">`, cls, safe(attrs.String()))
	writeRuns(b, l.GetGutter())
	b.raw(`</span><span class="line-tail">`)
	writeRuns(b, l.GetCode())
	b.raw(`</span></span>`)
}
