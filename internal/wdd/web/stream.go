package web

import (
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
)

// The stream page of an agent session or of any pane, as the stream
// page of the webdiff of today. app.js gets the rows with
// StreamTerminal.

// piAgent is the agent that has the prompt navigation and the thinking
// toggle.
const piAgent = "pi"

// stream serves /stream/<kind>/<name>/?n=: session n of a checkout. If
// it does not run, the page starts it.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	ref, ok := checkoutRef(r.PathValue("kind"), r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	n, ok := sessionNumber(r.URL.Query())
	if !ok {
		http.Error(w, "bad session number", http.StatusBadRequest)
		return
	}
	resp, err := call(r.Context(), s.hub.GetSession, &hubv1.GetSessionRequest{
		Target: &hubv1.GetSessionRequest_Checkout{
			Checkout: &hubv1.CheckoutSession{
				Ref: ref,
				N:   n,
			},
		},
	})
	if err != nil {
		fail(w, err)
		return
	}
	v := resp.GetSession()
	if !v.GetRunning() {
		http.Redirect(w, r, "/agent"+refURL(ref)+sessionQuery(n, r.URL.Query().Get("agent")), http.StatusSeeOther)
		return
	}
	s.writeStream(w, v, ref)
}

// pane serves /pane?paneID=: any pane.
func (s *Server) pane(w http.ResponseWriter, r *http.Request) {
	resp, err := call(r.Context(), s.hub.GetSession, &hubv1.GetSessionRequest{
		Target: &hubv1.GetSessionRequest_PaneId{
			PaneId: r.URL.Query().Get("paneID"),
		},
	})
	if err != nil {
		fail(w, err)
		return
	}
	v := resp.GetSession()
	s.writeStream(w, v, v.GetHeading().GetRef())
}

// startAgent serves /agent/<kind>/<name>/: it finds or starts an agent
// session of the checkout, then goes to its stream page. ?n= selects the
// session, ?new=1 starts a new session with the lowest free number,
// ?agent= selects the agent, and ?resume= continues the Pi session of
// an archive.
func (s *Server) startAgent(w http.ResponseWriter, r *http.Request) {
	ref, ok := checkoutRef(r.PathValue("kind"), r.PathValue("name"))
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
	resp, err := call(r.Context(), s.hub.StartSession, &hubv1.StartSessionRequest{
		Ref:             ref,
		N:               n,
		NewSession:      q.Get("new") == "1",
		Agent:           q.Get("agent"),
		ResumeHistoryId: q.Get("resume"),
	})
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/stream"+refURL(ref)+sessionQuery(resp.GetN(), ""), http.StatusSeeOther)
}

func historyListURL(ref *hubv1.CheckoutRef) string {
	return "/history/?" + url.Values{
		"kind": {kindSegment(ref)},
		"name": {ref.GetName()},
	}.Encode()
}

// writeStream writes the stream page of v. ref is the checkout of the
// pane, or nil.
func (s *Server) writeStream(w http.ResponseWriter, v *hubv1.SessionView, ref *hubv1.CheckoutRef) {
	agent := v.GetAgent()
	managed := v.GetManaged()
	n := v.GetN()
	isWorktree := ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	var b hb
	b.raw(`<div class="page-heading">`)
	if ref != nil {
		writeHeadingTitleRow(&b, v.GetHeading(), summaryHTML(v.GetHeading().GetStats()))
	} else {
		b.f(`<div class="page-heading-row"><span class="branch">%s</span></div>`, v.GetSession())
	}
	b.raw(`<div class="header-buttons">`)
	b.raw(`<a class="toggle" href="/">home</a>`)
	if ref != nil {
		diff := refURL(ref)
		if managed {
			diff += sessionQuery(n, "")
		}
		b.f(`<a class="toggle" href="%s">diff</a>`, diff)
	}
	if managed && v.GetTag() != "" {
		b.f(`<span class="session-tag" title="agent session %d of this checkout">%s</span>`, n, v.GetTag())
	}
	if ref != nil {
		b.raw(`<button class="toggle" type="button" id="diff-more-toggle" aria-expanded="false" aria-controls="diff-more-menu">more &#x25be;</button>`)
		b.raw(`<div class="diff-more-menu" id="diff-more-menu" hidden>`)
		b.raw(`<button class="toggle add-comment-btn" type="button" id="wt-new-btn" title="create a worktree from this checkout">+ worktree</button>`)
		b.f(`<a class="toggle add-comment-btn" id="new-agent-btn" href="%s" title="start a new %s session in this checkout">+ agent</a>`, newAgentURL(ref, agent), agent)
		writeOtherSessionLinks(&b, ref, n, v.GetOtherSessions())
		if isWorktree {
			writeRenameButton(&b, ref, v.GetHeading().GetBranch())
		}
		if agent == piAgent {
			b.raw(`<button class="toggle" type="button" id="pane-toggle-thinking" title="collapse or expand the agent's thinking blocks (ctrl+t)">toggle thinking</button>`)
		}
		b.raw(`</div>`)
	}
	b.raw(`<div class="header-buttons-right">`)
	if ref != nil {
		b.f(`<a class="toggle wide-only" href="%s" title="previous sessions of this checkout">session history</a>`, historyListURL(ref))
		var canStop safe
		if managed {
			canStop = ` data-can-stop="1"`
		}
		b.f(`<button class="toggle danger" type="button" id="restart-session" data-repo-url="%s" data-session-n="%d" data-agent-id="%s" data-agent-choices="%s"%s>restart session</button>`,
			refURL(ref), n, agent, strings.Join(v.GetAgents(), ","), canStop)
	}
	if managed && ref == nil {
		b.raw(`<button class="toggle danger" type="button" id="stop-session">stop session</button>`)
	}
	if isWorktree {
		b.f(`<button class="toggle danger" type="button" id="wt-remove-btn" data-name="%s" title="remove this worktree">remove</button>`, ref.GetName())
	}
	b.raw(`</div></div>`)
	if ref != nil {
		writeWorktreeCreateRow(&b, ref, v.GetBranchPrefix())
	}
	b.raw(`</div>`)
	// data-with-heading asks the stream for the heading of the
	// checkout when it changes.
	withHeading := ref != nil
	var spinning safe
	if v.GetSpinning() {
		spinning = ` data-spinning="1"`
	}
	b.f(`<div id="pane-tail" data-pane-id="%s" data-agent-session="%s" data-with-heading="%t"%s class="term-container"><div class="term-inner"></div></div>`,
		v.GetPaneId(), v.GetSession(), withHeading, spinning)
	b.raw(`<div class="pane-nav" id="pane-nav" hidden>`)
	if agent == piAgent {
		b.raw(`<button class="toggle" type="button" id="nav-prev" title="scroll to the previous prompt or answer">&#x2191; prev</button>`)
		b.raw(`<button class="toggle" type="button" id="nav-next" title="scroll to the next prompt or answer">&#x2193; next</button>`)
	}
	b.raw(`<button class="toggle" type="button" id="jump-bottom">jump to bottom</button>`)
	b.raw(`</div>`)
	b.raw(`<div class="stream-toolbar"><div class="stream-toolbar-row">`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Escape" title="send Escape">esc</button>`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Left" title="send left arrow">←</button>`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Up" title="send up arrow">↑</button>`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Down" title="send down arrow">↓</button>`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Right" title="send right arrow">→</button>`)
	b.raw(`<button class="toggle stream-key" type="button" data-key="Enter" title="send Enter">enter</button>`)
	b.raw(`<button class="toggle stream-quote" type="button" id="pane-quote" title="select text in the pane to quote it" disabled>quote</button>`)
	b.raw(`</div>`)
	b.raw(`<div class="stream-attachments" id="stream-attachments" hidden></div>`)
	b.raw(`<div class="stream-toolbar-row">`)
	b.raw(`<button class="toggle stream-attach" type="button" id="pane-attach" title="attach a large paste or file">📎</button>`)
	b.raw(`<textarea id="pane-msg" class="stream-msg" rows="1" placeholder="message…" autocomplete="off"></textarea>`)
	b.raw(`<button class="toggle stream-send" type="button" id="pane-send">send</button>`)
	b.raw(`</div></div>`)
	s.page(w, b.String(), agent)
}

// isNotFound reports whether err is a "not found" error of the hub
// service.
func isNotFound(err error) bool {
	return connect.CodeOf(err) == connect.CodeNotFound
}
