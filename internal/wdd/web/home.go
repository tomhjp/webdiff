package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// The home page, as the home page of the webdiff of today.

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	resp, err := call(r.Context(), s.hub.GetHome, &hubv1.GetHomeRequest{})
	if err != nil {
		fail(w, err)
		return
	}
	h := resp.GetHome()
	now := time.Now()
	var b hb
	b.raw(`<div class="header"><div class="header-left">`)
	b.f(`<span class="branch">%s</span><span class="workdir">%s</span>`, h.GetRootName(), h.GetRootDisplayPath())
	b.raw(`</div><div class="header-right"><a class="toggle" href="/history/" title="archived agent sessions">history</a></div></div>`)

	// The repos that are developed on main show above all sections,
	// without a heading.
	if len(h.GetOnMain()) > 0 {
		b.raw(`<div class="dir-list on-main-list">`)
		for _, row := range h.GetOnMain() {
			b.raw(`<div class="dir-group">`)
			writeDirRow(&b, row)
			for _, sr := range row.GetSessions() {
				writeSessionRow(&b, sr, true, now)
			}
			b.raw(`</div>`)
		}
		b.raw(`</div>`)
	}

	if len(h.GetRepos()) > 0 || len(h.GetOnMain()) == 0 {
		writeSectionStart(&b, "repos", "repos", len(h.GetRepos()))
		for _, repo := range h.GetRepos() {
			writeRepoActionsGroup(&b, repo, h, now)
		}
		if len(h.GetRepos()) == 0 {
			b.raw(`<p class="empty">No git repos under this directory.</p>`)
		}
		writeSectionEnd(&b)
	}

	var nworktrees int
	for _, g := range h.GetWorktreeGroups() {
		nworktrees += len(g.GetWorktrees())
	}
	if nworktrees > 0 {
		writeSectionStart(&b, "worktrees", "worktrees", nworktrees)
		for _, g := range h.GetWorktreeGroups() {
			writeBranchGroup(&b, g, now)
		}
		writeSectionEnd(&b)
	}

	if len(h.GetOtherSessions()) > 0 {
		writeSectionStart(&b, "sessions", "other sessions", len(h.GetOtherSessions()))
		for _, sr := range h.GetOtherSessions() {
			writeSessionRow(&b, sr, false, now)
		}
		writeSectionEnd(&b)
	}
	s.page(w, b.String(), h.GetDefaultAgent())
}

// writeSectionStart opens a home page section that the user can
// collapse. app.js keeps the open or closed state of key.
func writeSectionStart(b *hb, key, title string, count int) {
	b.f(`<details class="home-section" data-section="%s" open>`, key)
	b.f(`<summary class="section-title">%s<span class="section-count" data-stat="%d"></span></summary>`, title, count)
	b.raw(`<div class="dir-list">`)
}

func writeSectionEnd(b *hb) {
	b.raw(`</div></details>`)
}

// writeTitle writes label and the path of the checkout. CSS shows the
// label on a narrow screen, and the path on a wide screen.
func writeTitle(b *hb, label, displayPath string) {
	if displayPath == "" {
		b.text(label)
		return
	}
	b.f(`<span class="title-short">%s</span><span class="title-full">%s</span>`, label, displayPath)
}

// writeCopyButton writes a button that copies the path of a checkout.
// The text is the path with "~", as on the page.
func writeCopyButton(b *hb, displayPath, cls string) {
	if displayPath == "" {
		return
	}
	b.f(`<button class="%s" type="button" data-copy="%s" title="copy %s">📋</button>`, cls, displayPath, displayPath)
}

// writeDirRow writes the row of a repo that is developed on main: a
// link to its diff page with its stats and branch.
func writeDirRow(b *hb, row *hubv1.CheckoutRow) {
	cls := "dir-row repo-row"
	if row.GetBroken() {
		cls += " dir-broken"
	}
	b.raw(`<div class="dir-row-wrap">`)
	b.f(`<a class="%s" href="%s"><span class="dir-name">`, cls, refURL(row.GetRef()))
	writeTitle(b, row.GetLabel(), row.GetDisplayPath())
	b.raw(`</span><span class="dir-stats">`)
	if !row.GetBroken() && row.GetError() == "" {
		writeSummary(b, row.GetAllChanges())
	}
	b.raw(`</span>`)
	switch {
	case row.GetBroken():
		b.raw(`<span class="dir-branch dir-folder-tag">broken</span>`)
	case row.GetError() != "":
		b.f(`<span class="dir-branch dir-folder-tag" title="%s">unavailable</span>`, row.GetError())
	default:
		b.f(`<span class="dir-branch">%s</span>`, row.GetBranchLabel())
	}
	b.raw(`</a>`)
	writeCopyButton(b, row.GetDisplayPath(), "dir-copy")
	b.raw(`</div>`)
}

// writeWorktreeRow writes the row of a worktree in a branch group: a
// link with the repo name and the stats, then the commit count, which
// shows and hides the commit rows.
func writeWorktreeRow(b *hb, row *hubv1.CheckoutRow) {
	cls := "dir-row repo-row"
	if row.GetBroken() {
		cls += " dir-broken"
	}
	b.raw(`<div class="dir-row-wrap">`)
	b.f(`<div class="%s"><a class="dir-link" href="%s"><span class="dir-name">`, cls, refURL(row.GetRef()))
	writeTitle(b, row.GetLabel(), row.GetDisplayPath())
	b.raw(`</span><span class="dir-stats">`)
	if !row.GetBroken() && row.GetError() == "" {
		writeSummary(b, row.GetAllChanges())
	}
	b.raw(`</span></a>`)
	switch {
	case row.GetBroken():
		b.raw(`<span class="dir-branch dir-folder-tag">broken</span>`)
	case row.GetError() != "":
		b.f(`<span class="dir-branch dir-folder-tag" title="%s">unavailable</span>`, row.GetError())
	default:
		writeCommitState(b, row)
	}
	b.raw(`</div>`)
	writeCopyButton(b, row.GetDisplayPath(), "dir-copy")
	b.raw(`</div>`)
}

func commitListID(row *hubv1.CheckoutRow) string {
	return "commits-" + kindSegment(row.GetRef()) + "-" + row.GetRef().GetName()
}

func hasCommitList(row *hubv1.CheckoutRow) bool {
	return !row.GetBroken() && (row.GetCommitCount() > 0 || row.GetDirty())
}

func writeCommitState(b *hb, row *hubv1.CheckoutRow) {
	noun := "commits"
	if row.GetCommitCount() == 1 {
		noun = "commit"
	}
	if hasCommitList(row) {
		b.f(`<button class="dir-commits commit-toggle" type="button" aria-expanded="false" aria-controls="%s" title="show or hide the commits">%d %s</button>`,
			commitListID(row), row.GetCommitCount(), noun)
	} else {
		b.f(`<span class="dir-commits">%d %s</span>`, row.GetCommitCount(), noun)
	}
	if row.GetDirty() {
		b.raw(`<span class="dir-dirty" title="uncommitted changes" aria-label="uncommitted changes">●</span>`)
	} else {
		b.raw(`<span class="dir-dirty"></span>`)
	}
}

// writeCommitList writes a row for each commit of row, the oldest
// first, then a row for the uncommitted changes. Each commit row links
// to its commit view.
func writeCommitList(b *hb, row *hubv1.CheckoutRow) {
	if !hasCommitList(row) {
		return
	}
	b.f(`<div class="commit-list" id="%s" hidden>`, commitListID(row))
	if earlier := row.GetEarlierCommits(); earlier > 0 {
		noun := "commits"
		if earlier == 1 {
			noun = "commit"
		}
		b.f(`<div class="dir-row commit-row commit-more"><span class="dir-name">… %d earlier %s</span></div>`, earlier, noun)
	}
	for _, c := range row.GetCommits() {
		b.f(`<a class="dir-row commit-row" href="%s" title="view commit %s"><span class="commit-row-sha">%s</span><span class="dir-name">%s</span><span class="dir-stats">`,
			commitViewURL(row.GetRef(), 0, c.GetSha()), c.GetSha(), c.GetSha()[:min(7, len(c.GetSha()))], c.GetSubject())
		writeLineCounts(b, c.GetSummary())
		b.raw(`</span></a>`)
	}
	if row.GetDirty() {
		b.raw(`<div class="dir-row commit-row commit-uncommitted"><span class="commit-row-sha">●</span><span class="dir-name">uncommitted</span><span class="dir-stats">`)
		writeLineCounts(b, row.GetUncommitted())
		b.raw(`</span></div>`)
	}
	b.raw(`</div>`)
}

// commitViewURL is the URL of the commit view of sha. It keeps the
// session number n.
func commitViewURL(ref *hubv1.CheckoutRef, n int32, sha string) string {
	v := url.Values{}
	if n > 1 {
		v.Set("n", strconvI(n))
	}
	v.Set("commit", sha)
	return refURL(ref) + "?" + v.Encode()
}

// writeLineCounts writes the inserted and deleted lines of s. The
// counts are in data-stat and not in text, so that iOS does not make
// them phone links (see .stats-ins in style.css).
func writeLineCounts(b *hb, s *hubv1.Summary) {
	if s.GetInsertions() > 0 {
		b.f(`<span class="stats-ins" data-stat="+%d"></span>`, s.GetInsertions())
	}
	if s.GetInsertions() > 0 && s.GetDeletions() > 0 {
		b.raw(` `)
	}
	if s.GetDeletions() > 0 {
		b.f(`<span class="stats-del" data-stat="-%d"></span>`, s.GetDeletions())
	}
}

func writeSummary(b *hb, s *hubv1.Summary) {
	if s.GetFiles() == 0 {
		return
	}
	noun := "files"
	if s.GetFiles() == 1 {
		noun = "file"
	}
	b.f(`<span class="stats-files">%d %s</span>`, s.GetFiles(), noun)
	if s.GetInsertions() > 0 {
		b.f(` <span class="stats-ins" data-stat="+%d"></span>`, s.GetInsertions())
	}
	if s.GetDeletions() > 0 {
		b.f(` <span class="stats-del" data-stat="-%d"></span>`, s.GetDeletions())
	}
}

// summaryHTML returns the stats of s in a .stats span, or "".
func summaryHTML(s *hubv1.Summary) safe {
	if s.GetFiles() == 0 {
		return ""
	}
	var b hb
	b.raw(`<span class="stats">`)
	writeSummary(&b, s)
	b.raw(`</span>`)
	return safe(b.String())
}

// writeBranchGroup writes one group of the worktrees section: the
// branch, its pull requests and issues, then each worktree with its
// commits and sessions.
func writeBranchGroup(b *hb, g *hubv1.BranchGroup, now time.Time) {
	b.raw(`<div class="dir-group branch-group">`)
	b.f(`<div class="branch-title"><span class="branch-title-name">%s</span>`, g.GetTitle())
	withRepo := false
	for _, pr := range g.GetPullRequests() {
		withRepo = withRepo || pr.GetRepo() != g.GetPullRequests()[0].GetRepo()
	}
	for _, pr := range g.GetPullRequests() {
		writePRBadge(b, pr, withRepo)
	}
	writeGroupIssues(b, g.GetIssues())
	b.raw(`</div>`)
	for _, row := range g.GetWorktrees() {
		writeWorktreeRow(b, row)
		writeCommitList(b, row)
		for _, sr := range row.GetSessions() {
			writeSessionRow(b, sr, true, now)
		}
	}
	b.raw(`</div>`)
}

// writeRepoActionsGroup writes a repo that is not developed on main: its
// name with buttons that start a worktree or an agent, then its
// sessions.
func writeRepoActionsGroup(b *hb, repo *hubv1.RepoRow, h *hubv1.Home, now time.Time) {
	formID := "wt-create-" + kindSegment(repo.GetRef()) + "-" + repo.GetRef().GetName()
	b.raw(`<div class="dir-group"><div class="dir-row-wrap">`)
	b.raw(`<div class="dir-row repo-row repo-head"><span class="dir-name">`)
	writeTitle(b, repo.GetName(), repo.GetDisplayPath())
	b.raw(`</span></div><span class="repo-actions">`)
	b.f(`<button class="toggle add-comment-btn" type="button" data-wt-form="%s" title="create a worktree of %s">+ worktree</button>`, formID, repo.GetName())
	b.f(`<a class="toggle add-comment-btn" href="%s" title="start a new %s session in %s">+ agent</a>`,
		newAgentURL(repo.GetRef(), ""), h.GetDefaultAgent(), repo.GetName())
	b.raw(`</span>`)
	writeCopyButton(b, repo.GetDisplayPath(), "dir-copy")
	b.raw(`</div>`)
	b.f(`<div class="wt-create-row home-wt-create" id="%s" data-repo="%s" data-kind="%s" data-open="agent" hidden>`,
		formID, repo.GetRef().GetName(), kindSegment(repo.GetRef()))
	b.f(`<input type="text" class="wt-branch-input" value="%s" placeholder="branch name (e.g. tongue/foo)" aria-label="branch name" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false">`,
		h.GetBranchPrefix())
	b.raw(`<label class="wt-from-main"><input type="checkbox" checked> from main (otherwise this HEAD)</label>`)
	b.raw(`<button type="button" class="toggle send-btn wt-create-submit">create</button>`)
	b.raw(`<button type="button" class="toggle wt-create-cancel">cancel</button>`)
	b.raw(`</div>`)
	for _, sr := range repo.GetSessions() {
		writeSessionRow(b, sr, true, now)
	}
	b.raw(`</div>`)
}

// newAgentURL is the URL that starts a new agent session in ref, with
// the lowest free session number.
func newAgentURL(ref *hubv1.CheckoutRef, agent string) string {
	v := url.Values{}
	v.Set("new", "1")
	if agent != "" {
		v.Set("agent", agent)
	}
	return "/agent" + refURL(ref) + "?" + v.Encode()
}

// sessionHref is the URL of a session row: the stream page of a live
// pane, or the archive of a stopped session.
func sessionHref(sr *hubv1.SessionRow) string {
	if sr.GetStopped() {
		return "/history/" + url.PathEscape(sr.GetHistoryId())
	}
	return "/pane?" + url.Values{"paneID": {sr.GetPaneId()}}.Encode()
}

// writeSessionRow writes one session row. A nested row shows below its
// checkout, so it does not show the session name or the branch. Only a
// live row has data-session, so that app.js shows its spinner.
func writeSessionRow(b *hb, sr *hubv1.SessionRow, nested bool, now time.Time) {
	cls := "dir-row pane-row"
	if nested {
		cls += " session-row"
	}
	var attrs safe
	if sr.GetStopped() {
		cls += " session-stopped"
	} else {
		var a hb
		a.f(` data-session="%s"`, sr.GetSession())
		attrs = safe(a.String())
		if sr.GetSpinning() {
			cls += " session-spinning"
		}
	}
	b.f(`<a class="%s" href="%s" title="%s"%s>`, cls, sessionHref(sr), sr.GetLabel(), attrs)
	if nested {
		b.f(`<span class="dir-name">%s</span>`, sr.GetDescription())
	} else {
		desc := sr.GetDescription()
		if sr.GetBranch() != "" {
			desc += " · " + sr.GetBranch()
		}
		b.f(`<span class="dir-name">%s</span><span class="dir-stats">%s</span>`, sr.GetLabel(), desc)
	}
	b.f(`<span class="dir-branch">%s</span></a>`, formatLastUsed(sr.GetLastUsed().AsTime(), now))
}

// writePRBadge writes a link to the GitHub page of pr.
func writePRBadge(b *hb, pr *hubv1.PullRequest, withRepo bool) {
	if pr == nil || pr.GetNumber() <= 0 || !repoPattern(pr.GetRepo()) {
		return
	}
	cls := "pr-badge"
	mark := "●"
	review := "not approved"
	switch pr.GetReview() {
	case hubv1.ReviewState_REVIEW_STATE_UNSPECIFIED:
		cls += " pr-unknown"
		mark = "○"
		review = "review state not known"
	case hubv1.ReviewState_REVIEW_STATE_APPROVED:
		cls += " pr-approved"
		mark = "✓"
		review = "approved"
	case hubv1.ReviewState_REVIEW_STATE_CHANGES_REQUESTED:
		cls += " pr-pending"
		review = "changes requested"
	default:
		cls += " pr-pending"
	}
	state := ""
	switch pr.GetState() {
	case hubv1.PullRequestState_PULL_REQUEST_STATE_MERGED:
		state = "merged"
	case hubv1.PullRequestState_PULL_REQUEST_STATE_CLOSED:
		state = "closed"
	case hubv1.PullRequestState_PULL_REQUEST_STATE_DRAFT:
		state = "draft"
	}
	label := "#" + strconvI(pr.GetNumber())
	if withRepo {
		_, name, _ := strings.Cut(pr.GetRepo(), "/")
		label = name + label
	}
	title := pr.GetRepo() + "#" + strconvI(pr.GetNumber())
	if pr.GetTitle() != "" {
		title += ": " + pr.GetTitle()
	}
	title += " (" + review
	if state != "" {
		title += ", " + state
	}
	title += ")"
	href := "https://github.com/" + pr.GetRepo() + "/pull/" + strconvI(pr.GetNumber())
	b.f(`<a class="%s" href="%s" target="_blank" rel="noopener noreferrer" title="%s"><span class="pr-mark" aria-label="%s">%s</span>%s`,
		cls, href, title, review, mark, label)
	if state != "" {
		b.f(`<span class="pr-state">%s</span>`, state)
	}
	b.raw(`</a>`)
}

// writeGroupIssues writes the issues of a branch group, and a button
// that lets the user write them (see setupBranchIssues in app.js).
func writeGroupIssues(b *hb, gi *hubv1.BranchIssues) {
	if gi == nil || (len(gi.GetIssues()) == 0 && gi.GetBranch() == "") {
		return
	}
	var manual []string
	for _, ref := range gi.GetManual() {
		manual = append(manual, ref.GetLabel())
	}
	b.f(`<span class="branch-issues" data-branch="%s" data-repo="%s" data-manual="%s">`,
		gi.GetBranch(), gi.GetBaseRepo(), strings.Join(manual, " "))
	for _, ref := range gi.GetIssues() {
		if !repoPattern(ref.GetRepo()) || ref.GetNumber() <= 0 {
			continue
		}
		href := "https://github.com/" + ref.GetRepo() + "/issues/" + strconvI(ref.GetNumber())
		b.f(`<a class="issue-link" href="%s" target="_blank" rel="noopener noreferrer" title="%s">%s</a>`,
			href, ref.GetRepo()+"#"+strconvI(ref.GetNumber()), ref.GetLabel())
	}
	switch {
	case gi.GetBranch() == "":
	case len(gi.GetIssues()) == 0:
		b.raw(`<button class="issue-edit issue-add" type="button" title="add the issue numbers of this branch">+ issue</button>`)
	case len(gi.GetManual()) > 0:
		b.raw(`<button class="issue-edit" type="button" title="change the issue numbers of this branch" aria-label="change the issue numbers">✎</button>`)
	}
	b.raw(`</span>`)
}
