package main

import (
	"strings"
	"testing"

	"github.com/tomhjp/webdiff/internal/prs"
	"github.com/tomhjp/webdiff/internal/repostats"
)

// The tests of the tracker are in package prs.

func TestPRBadgeHTML(t *testing.T) {
	pr := &prs.PR{
		Repo:   "tailscale/corp",
		Number: 42,
		Title:  "fix <thing>",
		State:  "OPEN",
	}
	if got := prBadgeHTML(nil, false); got != "" {
		t.Errorf("nil PR: got %q", got)
	}
	got := prBadgeHTML(pr, false)
	for _, want := range []string{
		`class="pr-badge pr-pending"`,
		`href="https://github.com/tailscale/corp/pull/42"`,
		`>●</span>#42</a>`,
		`fix &lt;thing&gt;`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("pending badge %q does not contain %q", got, want)
		}
	}

	pr.Approved = true
	pr.State = "MERGED"
	got = prBadgeHTML(pr, true)
	for _, want := range []string{
		`class="pr-badge pr-approved"`,
		`>✓</span>corp#42<span class="pr-state">merged</span></a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("approved badge %q does not contain %q", got, want)
		}
	}
}

// The pull requests of a branch group show on the line of the branch.
// They name their repos only when the repos are not all the same.
func TestBranchGroupPRs(t *testing.T) {
	g := branchGroup{
		Title: "foo",
		PRs: []*prs.PR{
			{Repo: "tailscale/corp", Number: 1, State: "OPEN", Approved: true},
		},
	}
	var b strings.Builder
	writeBranchGroup(&b, g, func(repostats.Target) []homeSession { return nil })
	want := `<div class="branch-title"><span class="branch-title-name">foo</span><a class="pr-badge pr-approved"`
	if !strings.Contains(b.String(), want) {
		t.Fatalf("got %s, want it to contain %s", b.String(), want)
	}
	if !strings.Contains(b.String(), `</span>#1</a></div>`) {
		t.Errorf("one repo: got %s, want the label #1", b.String())
	}

	g.PRs = append(g.PRs, &prs.PR{
		Repo:   "tailscale/tailscale",
		Number: 2,
		State:  "OPEN",
	})
	b.Reset()
	writeBranchGroup(&b, g, func(repostats.Target) []homeSession { return nil })
	for _, want := range []string{`</span>corp#1</a>`, `</span>tailscale#2</a></div>`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("two repos: got %s, want it to contain %s", b.String(), want)
		}
	}
}

func TestPRBadgeHTMLReviewUnknown(t *testing.T) {
	got := prBadgeHTML(&prs.PR{
		Repo:          "o/r",
		Number:        7,
		ReviewUnknown: true,
	}, false)
	for _, want := range []string{
		`class="pr-badge pr-unknown"`,
		`title="o/r#7 (review state not known)"`,
		`>○</span>#7</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("badge %q does not contain %q", got, want)
		}
	}
}
