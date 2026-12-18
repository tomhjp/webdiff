package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tomhjp/webdiff/internal/prs"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// prTracker finds the GitHub pull request of the branch of each
// checkout (see package prs). It is nil when the tracker has no source.
// A nil tracker finds no pull requests.
var prTracker *prs.Tracker

// startPRTracker starts t. The tail of the mutation log keeps a copy of
// the last log segment in a temporary directory, which it removes only
// when it stops. Thus on SIGTERM or SIGINT, stop t before the process
// exits.
func startPRTracker(t *prs.Tracker) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t.Run(ctx)
	}()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, os.Interrupt)
	go func() {
		sig := <-sigs
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		log.Printf("exit on %v", sig)
		os.Exit(0)
	}()
}

// targetPRQuery returns the query of the pull request of target, from
// the stats of the checkout.
func targetPRQuery(target repostats.Target) prs.Query {
	return prs.Query{
		Repo:       cachedCheckoutRepo(target.Path),
		Branch:     target.Branch,
		HeadSHA:    target.HeadSHA,
		LastCommit: target.LastCommit(),
	}
}

// lookupPR returns the pull request of the checkout of kind and name,
// or nil.
func lookupPR(ctx context.Context, kind, name string) *prs.PR {
	if prTracker == nil || statsManager == nil {
		return nil
	}
	target, ok := statsManager.Lookup(repostats.Kind(kind), name)
	if !ok {
		return nil
	}
	return prTracker.LookupOne(ctx, targetPRQuery(target))
}

// prChanges returns a channel that is closed when a pull request
// changes, or nil.
func prChanges() <-chan struct{} {
	if prTracker == nil {
		return nil
	}
	return prTracker.Changes()
}

// checkoutGitHubRepo returns the "owner/name" of the GitHub repo of the
// default remote of the checkout at dir, or "" if it has none.
func checkoutGitHubRepo(dir string) string {
	remote, ok := defaultRemote(dir)
	if !ok {
		return ""
	}
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", remote).Output()
	if err != nil {
		return ""
	}
	repo, err := prs.GitHubRepo(strings.TrimSpace(string(out)))
	if err != nil {
		return ""
	}
	return repo
}

// prBadgeHTML returns a link to the GitHub page of pr, or "" if pr is
// nil. A green tick shows that the pull request is approved, and a
// yellow circle shows that it is not. A grey ring shows that the review
// state is not known. withRepo adds the name of the
// repo to the label, for a line that shows pull requests of more than
// one repo.
func prBadgeHTML(pr *prs.PR, withRepo bool) string {
	if pr == nil {
		return ""
	}
	cls := "pr-badge"
	mark := "●"
	review := "not approved"
	switch {
	case pr.ReviewUnknown:
		cls += " pr-unknown"
		mark = "○"
		review = "review state not known"
	case pr.Approved:
		cls += " pr-approved"
		mark = "✓"
		review = "approved"
	case pr.ChangesRequested:
		cls += " pr-pending"
		review = "changes requested"
	default:
		cls += " pr-pending"
	}
	state := ""
	switch {
	case pr.State == "MERGED":
		state = "merged"
	case pr.State == "CLOSED":
		state = "closed"
	case pr.Draft:
		state = "draft"
	}
	label := "#" + strconv.Itoa(int(pr.Number))
	if withRepo {
		_, name, _ := strings.Cut(pr.Repo, "/")
		label = name + label
	}
	title := pr.Repo + "#" + strconv.Itoa(int(pr.Number))
	if pr.Title != "" {
		title += ": " + pr.Title
	}
	title += " (" + review
	if state != "" {
		title += ", " + state
	}
	title += ")"

	var b strings.Builder
	fmt.Fprintf(&b, `<a class="%s" href="%s" target="_blank" rel="noopener" title="%s"><span class="pr-mark" aria-label="%s">%s</span>%s`,
		cls,
		template.HTMLEscapeString(pr.URL()),
		template.HTMLEscapeString(title),
		review,
		mark,
		template.HTMLEscapeString(label))
	if state != "" {
		fmt.Fprintf(&b, `<span class="pr-state">%s</span>`, state)
	}
	b.WriteString(`</a>`)
	return b.String()
}
