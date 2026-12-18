package wdd

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
)

// GetHome returns the home view, as the home page of today makes it:
// the repos that are developed on main, the other repos, the worktrees
// grouped by branch, and the other sessions.
func (s *Server) GetHome(ctx context.Context, _ *connect.Request[hubv1.GetHomeRequest]) (*connect.Response[hubv1.GetHomeResponse], error) {
	info, err := call(ctx, s.sandbox.GetInfo, &sandboxv1.GetInfoRequest{})
	if err != nil {
		return nil, err
	}
	list, err := call(ctx, s.sandbox.ListCheckouts, &sandboxv1.ListCheckoutsRequest{})
	if err != nil {
		return nil, err
	}
	// Without sessions or history, the home view is still useful.
	sessions, _ := call(ctx, s.sandbox.ListSessions, &sandboxv1.ListSessionsRequest{})
	stopped, _ := call(ctx, s.sandbox.ListHistory, &sandboxv1.ListHistoryRequest{
		StoppedOnly: true,
	})
	h := buildHome(info, list.GetCheckouts(), sessions.GetPanes(), stopped.GetEntries())
	byRef := map[string]*sandboxv1.Checkout{}
	for _, c := range list.GetCheckouts() {
		if ref, ok := hubRef(c.GetRef()); ok {
			byRef[refKey(ref)] = c
		}
	}
	s.addGroupPRs(ctx, h, byRef)
	return connect.NewResponse(&hubv1.GetHomeResponse{
		Home: h,
	}), nil
}

func buildHome(info *sandboxv1.GetInfoResponse, checkouts []*sandboxv1.Checkout, panes []*sandboxv1.Pane, stopped []*sandboxv1.HistoryEntry) *hubv1.Home {
	home := info.GetHomeDir()
	h := &hubv1.Home{
		RootName:        visibleText(path.Base(info.GetRootDir())),
		RootDisplayPath: visibleText(tildePath(info.GetRootDir(), home)),
		BranchPrefix:    visibleText(info.GetBranchPrefix()),
		Agents:          info.GetAgents(),
		DefaultAgent:    info.GetDefaultAgent(),
	}

	// The session rows of each checkout, and the rows of the other
	// sessions, in the order of the sandbox: live panes by their last
	// use, then stopped sessions.
	byRef := map[string][]*hubv1.SessionRow{}
	var other []*hubv1.SessionRow
	for _, p := range panes {
		row := liveRow(p)
		if ref, ok := hubRef(p.GetRef()); ok && p.GetManaged() {
			byRef[refKey(ref)] = append(byRef[refKey(ref)], row)
			continue
		}
		other = append(other, row)
	}
	for _, e := range stopped {
		row := stoppedRow(e)
		if ref, ok := hubRef(e.GetRef()); ok {
			byRef[refKey(ref)] = append(byRef[refKey(ref)], row)
			continue
		}
		other = append(other, row)
	}
	known := map[string]bool{}
	takeSessions := func(c *sandboxv1.Checkout) []*hubv1.SessionRow {
		ref, _ := hubRef(c.GetRef())
		known[refKey(ref)] = true
		return checkoutSessionRows(byRef[refKey(ref)], tildePath(c.GetPath(), home))
	}

	onMain := map[string]bool{}
	for _, name := range info.GetOnMainRepos() {
		onMain[name] = true
	}
	var worktrees []*sandboxv1.Checkout
	for _, c := range checkouts {
		ref, ok := hubRef(c.GetRef())
		if !ok {
			continue
		}
		switch {
		case ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_REPO && onMain[ref.GetName()]:
			row := checkoutRow(c, ref.GetName(), info)
			row.Sessions = takeSessions(c)
			h.OnMain = append(h.OnMain, row)
		case ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_REPO:
			h.Repos = append(h.Repos, &hubv1.RepoRow{
				Ref:         ref,
				Name:        visibleText(ref.GetName()),
				Path:        c.GetPath(),
				DisplayPath: visibleText(tildePath(c.GetPath(), home)),
				Sessions:    takeSessions(c),
			})
		default:
			worktrees = append(worktrees, c)
		}
	}

	// The worktrees with the most recent agent activity come first, then
	// the most recently created.
	activity := map[*sandboxv1.Checkout]int64{}
	for _, c := range worktrees {
		ref, _ := hubRef(c.GetRef())
		for _, row := range byRef[refKey(ref)] {
			activity[c] = max(activity[c], row.GetLastUsed().GetSeconds())
		}
	}
	slices.SortStableFunc(worktrees, func(a, b *sandboxv1.Checkout) int {
		if c := cmp.Compare(activity[b], activity[a]); c != 0 {
			return c
		}
		return b.GetCreated().AsTime().Compare(a.GetCreated().AsTime())
	})
	index := map[string]int{}
	for _, c := range worktrees {
		title := strings.TrimPrefix(c.GetBranch(), info.GetBranchPrefix())
		key := "branch:" + title
		if c.GetBranch() == "" || c.GetBranch() == "HEAD" {
			title = path.Base(c.GetPath())
			key = "path:" + c.GetPath()
		}
		i, ok := index[key]
		if !ok {
			i = len(h.WorktreeGroups)
			index[key] = i
			h.WorktreeGroups = append(h.WorktreeGroups, &hubv1.BranchGroup{
				Title: visibleText(title),
			})
		}
		label := c.GetParentRepo()
		if label == "" {
			label = c.GetRef().GetName()
		}
		row := checkoutRow(c, label, info)
		row.Sessions = takeSessions(c)
		h.WorktreeGroups[i].Worktrees = append(h.WorktreeGroups[i].Worktrees, row)
	}

	h.OtherSessions = append(h.OtherSessions, other...)
	// A session of a checkout that is not there any more is an other
	// session.
	var gone []string
	for key := range byRef {
		if !known[key] {
			gone = append(gone, key)
		}
	}
	slices.Sort(gone)
	for _, key := range gone {
		h.OtherSessions = append(h.OtherSessions, byRef[key]...)
	}
	return h
}

func summary(s *sandboxv1.Summary) *hubv1.Summary {
	return &hubv1.Summary{
		Files:      s.GetFiles(),
		Insertions: s.GetInsertions(),
		Deletions:  s.GetDeletions(),
	}
}

func checkoutRow(c *sandboxv1.Checkout, label string, info *sandboxv1.GetInfoResponse) *hubv1.CheckoutRow {
	ref, _ := hubRef(c.GetRef())
	row := &hubv1.CheckoutRow{
		Ref:         ref,
		Label:       visibleText(label),
		Path:        c.GetPath(),
		DisplayPath: visibleText(tildePath(c.GetPath(), info.GetHomeDir())),
		Broken:      c.GetBroken(),
		Error:       visibleText(c.GetError()),
		Branch:      visibleText(c.GetBranch()),
		BranchLabel: visibleText(strings.TrimPrefix(c.GetBranch(), info.GetBranchPrefix())),
		AllChanges:  summary(c.GetAllChanges()),
		CommitCount: c.GetCommitCount(),
		Uncommitted: summary(c.GetUncommitted()),
		Dirty:       c.GetUncommitted().GetFiles() > 0,
	}
	for _, cm := range c.GetCommits() {
		if !shaPattern.MatchString(cm.GetSha()) {
			continue
		}
		row.Commits = append(row.Commits, &hubv1.CommitRow{
			Sha:     cm.GetSha(),
			Subject: visibleText(cm.GetSubject()),
			Summary: summary(cm.GetSummary()),
		})
	}
	row.EarlierCommits = max(0, c.GetCommitCount()-int32(len(row.Commits)))
	return row
}

func liveRow(p *sandboxv1.Pane) *hubv1.SessionRow {
	desc := p.GetCommand()
	if t := p.GetTitle(); t != "" && t != p.GetCommand() {
		desc += " · " + t
	}
	row := &hubv1.SessionRow{
		Session:     visibleText(p.GetSession()),
		Label:       visibleText(p.GetSession() + ":" + p.GetIndex()),
		PaneId:      p.GetId(),
		Description: visibleText(desc),
		Agent:       visibleText(p.GetCommand()),
		LastUsed:    p.GetLastUsed(),
		Spinning:    p.GetSpinning(),
		Managed:     p.GetManaged(),
		N:           p.GetN(),
		Tag:         sessionTag(p.GetN()),
	}
	if ref, ok := hubRef(p.GetRef()); ok {
		row.Ref = ref
	}
	return row
}

func stoppedRow(e *sandboxv1.HistoryEntry) *hubv1.SessionRow {
	n := sessionNumber(e.GetSession())
	row := &hubv1.SessionRow{
		Session:     visibleText(e.GetSession()),
		Label:       visibleText(e.GetSession()),
		Description: "stopped",
		Branch:      visibleText(e.GetBranch()),
		LastUsed:    e.GetUpdated(),
		Stopped:     true,
		HistoryId:   e.GetId(),
		Managed:     true,
		N:           n,
		Tag:         sessionTag(n),
	}
	if ref, ok := hubRef(e.GetRef()); ok {
		row.Ref = ref
	}
	return row
}

// sessionNumber returns the number of a webdiff session name: n for a
// name that ends in "-wd<n>", else 1.
func sessionNumber(name string) int32 {
	i := strings.LastIndex(name, "-wd")
	if i < 0 {
		return 1
	}
	var n int32
	for _, r := range name[i+3:] {
		if r < '0' || r > '9' {
			return 1
		}
		n = n*10 + (r - '0')
	}
	if n < 2 {
		return 1
	}
	return n
}

// checkoutSessionRows sorts the rows of a checkout as the home page
// does: the live sessions by their numbers, then the stopped sessions.
// A live row shows the agent and the directory.
func checkoutSessionRows(rows []*hubv1.SessionRow, dir string) []*hubv1.SessionRow {
	for _, r := range rows {
		if r.GetStopped() {
			if r.GetTag() != "" {
				r.Description = "stopped " + r.GetTag()
			}
			continue
		}
		agent := r.GetAgent()
		if r.GetTag() != "" {
			agent = strings.TrimSpace(agent + " " + r.GetTag())
		}
		switch {
		case agent == "":
			r.Description = dir
		default:
			r.Description = agent + " · " + dir
		}
	}
	slices.SortStableFunc(rows, func(a, b *hubv1.SessionRow) int {
		if a.GetStopped() != b.GetStopped() {
			if a.GetStopped() {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.GetN(), b.GetN())
	})
	return rows
}
