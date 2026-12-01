package wdd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	sandboxv1 "github.com/tomhjp/webdiff/gen/webdiff/sandbox/v1alpha1"
)

// A mirror is a bare partial clone of an export repo of the sandbox, at
// <DataDir>/mirrors/<export>.git. It has the commits and trees of the
// fetched refs. git fetches a blob from the sandbox when a diff needs
// it. The refs of a checkout are refs/sandbox/<kind>/<slug>/{head,main,
// snapshot}.

func (s *Server) mirrorDir(export string) string {
	return filepath.Join(s.cfg.DataDir, "mirrors", export+".git")
}

func (s *Server) mirrorLock(export string) *sync.Mutex {
	mu, _ := s.fetchMu.LoadOrStore(export, new(sync.Mutex))
	return mu.(*sync.Mutex)
}

// ensureMirror makes the mirror of export if it is not there. The caller
// holds the mirror lock.
func (s *Server) ensureMirror(ctx context.Context, export string) (string, error) {
	dir := s.mirrorDir(export)
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		return dir, nil
	}
	tmp := dir + ".new"
	os.RemoveAll(tmp)
	if _, err := s.runGit(ctx, "", nil, nil, "init", "-q", "--bare", tmp); err != nil {
		return "", err
	}
	// The URL is the URL of the config of wdd and the name of the
	// export repo, which matches namePattern.
	remote := strings.TrimSuffix(s.cfg.Sandbox, "/") + "/git/" + export + ".git"
	for _, kv := range [][2]string{
		{"core.repositoryformatversion", "1"},
		{"extensions.partialClone", "sandbox"},
		{"remote.sandbox.url", remote},
		{"remote.sandbox.promisor", "true"},
		{"remote.sandbox.partialclonefilter", "blob:none"},
		// The same settings as gitSafety, so that they also hold for
		// git commands that do not get the -c flags.
		{"core.hooksPath", "/dev/null"},
		{"protocol.allow", "never"},
		{"protocol.http.allow", "always"},
		{"protocol.https.allow", "always"},
		{"http.followRedirects", "false"},
		{"transfer.fsckObjects", "true"},
		{"fetch.fsckObjects", "true"},
		{"gc.auto", "0"},
	} {
		if _, err := s.runGit(ctx, tmp, nil, nil, "config", kv[0], kv[1]); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// checkoutRefs are the commits of a checkout in its mirror.
type checkoutRefs struct {
	mirror   string
	head     string
	main     string // "" if there is no main ref
	snapshot string
}

// snapshotAndFetch asks the sandbox for a snapshot of ref, and fetches
// its commits into the mirror.
func (s *Server) snapshotAndFetch(ctx context.Context, ref *hubv1.CheckoutRef) (checkoutRefs, error) {
	sref, err := sandboxRef(ref)
	if err != nil {
		return checkoutRefs{}, err
	}
	snap, err := call(ctx, s.sandbox.Snapshot, &sandboxv1.SnapshotRequest{
		Ref: sref,
	})
	if err != nil {
		return checkoutRefs{}, err
	}
	export := snap.GetExportRepo()
	if !namePattern.MatchString(export) {
		return checkoutRefs{}, connect.NewError(connect.CodeDataLoss, fmt.Errorf("sandbox: bad export repo %q", export))
	}
	kind := "repos"
	if ref.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		kind = "worktrees"
	}
	// The prefix must be the one that wdd expects, so that the
	// sandbox cannot make wdd fetch other refs.
	wantPrefix := "refs/checkouts/" + kind + "/" + ref.GetName() + "/"
	if snap.GetRefPrefix() != wantPrefix {
		return checkoutRefs{}, connect.NewError(connect.CodeDataLoss, fmt.Errorf("sandbox: ref prefix %q, want %q", snap.GetRefPrefix(), wantPrefix))
	}
	refs := checkoutRefs{
		head:     snap.GetHeadSha(),
		main:     snap.GetMainSha(),
		snapshot: snap.GetSnapshotSha(),
	}
	for _, sha := range []string{refs.head, refs.snapshot} {
		if !shaPattern.MatchString(sha) {
			return checkoutRefs{}, connect.NewError(connect.CodeDataLoss, fmt.Errorf("sandbox: bad SHA %q", sha))
		}
	}
	if refs.main != "" && !shaPattern.MatchString(refs.main) {
		return checkoutRefs{}, connect.NewError(connect.CodeDataLoss, fmt.Errorf("sandbox: bad SHA %q", refs.main))
	}

	mu := s.mirrorLock(export)
	mu.Lock()
	defer mu.Unlock()
	dir, err := s.ensureMirror(ctx, export)
	if err != nil {
		return checkoutRefs{}, err
	}
	refs.mirror = dir
	if s.hasCommits(ctx, dir, refs) {
		return refs, nil
	}
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	local := "refs/sandbox/" + kind + "/" + ref.GetName() + "/"
	if _, err := s.runGit(fctx, dir, nil, nil, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
		"--filter=blob:none", "sandbox", "+"+wantPrefix+"*:"+local+"*"); err != nil {
		return checkoutRefs{}, connect.NewError(connect.CodeUnavailable, err)
	}
	// The refs could have moved after the snapshot. Then the view must
	// still show the snapshot that the sandbox told.
	if !s.hasCommits(ctx, dir, refs) {
		return checkoutRefs{}, connect.NewError(connect.CodeAborted, errors.New("the checkout changed during the fetch; try again"))
	}
	return refs, nil
}

// hasCommits reports whether the mirror has the commits of refs. It does
// not fetch a missing object.
func (s *Server) hasCommits(ctx context.Context, dir string, refs checkoutRefs) bool {
	for _, sha := range []string{refs.head, refs.main, refs.snapshot} {
		if sha == "" {
			continue
		}
		if _, err := s.runGit(ctx, dir, nil, []string{"GIT_NO_LAZY_FETCH=1"}, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return false
		}
	}
	return true
}
