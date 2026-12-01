package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/tomhjp/webdiff/internal/repostats"
)

// Export repos give the git objects of the checkouts to wdd (see
// docs/split/README.md, "Git data").
//
// Each repo under rootDir has an export repo: a bare repo at
// <exportRoot>/<name>.git (see exportName). Its objects/info/alternates names the objects
// of the real repo, so the export repo has all of them with no copy. The
// snapshots of the working trees go into the objects of the export repo,
// and the refs of the checkouts go into the export repo only:
//
//	refs/checkouts/<kind>/<slug>/head      HEAD of the checkout
//	refs/checkouts/<kind>/<slug>/main      the main ref of the merge base
//	refs/checkouts/<kind>/<slug>/snapshot  a commit of the working tree
//
// The user repos, their indexes, and their refs do not change. Worktrees
// use the export repo of their parent repo.
//
// exportHandler serves the export repos with git http-backend, for
// fetches only.

// exportRoot is the directory of the export repos. main sets it.
var exportRoot string

// maxSnapshotFile is the largest untracked file that a snapshot
// includes. A larger file is left out, and the snapshot tells its size.
// Tests change it.
var maxSnapshotFile int64 = 8 << 20

// exportNameRE is the pattern of the names of the export repos. A
// name comes from exportName.
var exportNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// exportLocks serializes the changes to each export repo.
var exportLocks sync.Map // name -> *sync.Mutex

func exportLock(name string) *sync.Mutex {
	mu, _ := exportLocks.LoadOrStore(name, new(sync.Mutex))
	return mu.(*sync.Mutex)
}

// exportRepoFor returns the name of the export repo of the checkout at
// abs, and the common git dir of its repo.
func exportRepoFor(ctx context.Context, abs string) (name, commonDir string, err error) {
	out, err := exec.CommandContext(ctx, "git", "-C", abs, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", "", fmt.Errorf("find the git dir of %s: %w", abs, err)
	}
	commonDir = strings.TrimSpace(string(out))
	return exportName(commonDir), commonDir, nil
}

// exportName returns the name of the export repo of the common git dir
// commonDir: a readable name of the repo, and a hash of commonDir. The
// hash makes the names of two repos different, also when the readable
// names are the same (for example ~/repos/foo/.git and ~/src/foo/.git,
// or the git dirs ~/repos/a.git and ~/repos/b.git, which once both had
// the name "repos"). Two repos with the same export repo would replace
// the alternates of each other.
func exportName(commonDir string) string {
	commonDir = filepath.Clean(commonDir)
	base := filepath.Base(commonDir)
	if base == ".git" {
		base = filepath.Base(filepath.Dir(commonDir))
	}
	base = strings.TrimSuffix(base, ".git")
	base = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '_'
	}, base)
	if len(base) > 64 {
		base = base[:64]
	}
	if base == "" || base[0] == '.' || base[0] == '-' {
		base = "repo" + base
	}
	sum := sha256.Sum256([]byte(commonDir))
	return base + "-" + hex.EncodeToString(sum[:4])
}

// ensureExportRepo makes the export repo name if it is not there, and
// points its alternates at the objects of commonDir.
func ensureExportRepo(ctx context.Context, name, commonDir string) (string, error) {
	dir := filepath.Join(exportRoot, name+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		init := exec.CommandContext(ctx, "git", "init", "-q", "--bare", dir)
		init.Dir = exportRoot
		if out, err := init.CombinedOutput(); err != nil {
			return "", fmt.Errorf("git init %s: %w: %s", dir, err, out)
		}
		for _, kv := range [][2]string{
			// wdd fetches with a filter, and fetches the blobs of a
			// partial clone by their SHAs.
			{"uploadpack.allowFilter", "true"},
			{"uploadpack.allowAnySHA1InWant", "true"},
			// http-backend serves only repos with this setting, or all
			// repos with GIT_HTTP_EXPORT_ALL.
			{"http.uploadpack", "true"},
			{"http.receivepack", "false"},
		} {
			cfg := exec.CommandContext(ctx, "git", "--git-dir", dir, "config", kv[0], kv[1])
			cfg.Dir = exportRoot
			if out, err := cfg.CombinedOutput(); err != nil {
				return "", fmt.Errorf("git config %s: %w: %s", kv[0], err, out)
			}
		}
	}
	// The name has a hash of commonDir, so only commonDir uses this
	// export repo. A different file is damaged: write it again.
	alt := filepath.Join(dir, "objects", "info", "alternates")
	want := filepath.Join(commonDir, "objects") + "\n"
	if b, err := os.ReadFile(alt); err != nil || string(b) != want {
		if err := os.WriteFile(alt, []byte(want), 0600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// checkoutSnapshot is the result of snapshotCheckout.
type checkoutSnapshot struct {
	ExportRepo string
	RefPrefix  string
	Head       string
	MainRef    string
	MainSHA    string
	Snapshot   string
	// Tree is the tree of Snapshot.
	Tree    string
	Omitted []omittedFile
}

type omittedFile struct {
	Path string
	Size int64
}

// snapshotCheckout records the working tree of ref as a commit in its
// export repo, and sets the refs of ref there.
func snapshotCheckout(ctx context.Context, ref repoRef) (checkoutSnapshot, error) {
	var snap checkoutSnapshot
	name, commonDir, err := exportRepoFor(ctx, ref.abs)
	if err != nil {
		return snap, err
	}
	mu := exportLock(name)
	mu.Lock()
	defer mu.Unlock()
	dir, err := ensureExportRepo(ctx, name, commonDir)
	if err != nil {
		return snap, err
	}
	git := func(env []string, stdin []byte, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = ref.abs
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = bytes.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	head, err := git(nil, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return snap, fmt.Errorf("the checkout has no commit: %w", err)
	}
	realIndex, err := git(nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return snap, err
	}

	// The private index starts as a copy of the real index, so that
	// git add does not hash the files that did not change. Then git add
	// makes it the working tree. New blobs go into the export repo.
	index := filepath.Join(dir, "webdiff-index-"+ref.kind+"-"+ref.name)
	env := []string{
		"GIT_INDEX_FILE=" + index,
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(dir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(commonDir, "objects"),
	}
	if err := copyFile(realIndex, index); errors.Is(err, os.ErrNotExist) {
		if _, err := git(env, nil, "read-tree", "HEAD"); err != nil {
			return snap, err
		}
	} else if err != nil {
		return snap, err
	}
	omitted, err := largeUntracked(ctx, ref.abs)
	if err != nil {
		return snap, err
	}
	// The pathspecs are in a file, so that many omitted files do not
	// make the command line too long.
	specs := []string{":(top)"}
	for _, f := range omitted {
		specs = append(specs, ":(top,exclude,literal)"+f.Path)
	}
	if _, err := git(env, []byte(strings.Join(specs, "\x00")), "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return snap, err
	}
	tree, err := git(env, nil, "write-tree")
	if err != nil {
		return snap, err
	}
	// A fixed author and date make the same working tree give the same
	// snapshot, so wdd does not fetch or render it again.
	fixed := append(env,
		"GIT_AUTHOR_NAME=webdiff", "GIT_AUTHOR_EMAIL=webdiff@sandbox", "GIT_AUTHOR_DATE=@0 +0000",
		"GIT_COMMITTER_NAME=webdiff", "GIT_COMMITTER_EMAIL=webdiff@sandbox", "GIT_COMMITTER_DATE=@0 +0000",
	)
	snapshot, err := git(fixed, []byte("webdiff snapshot of the working tree\n"), "commit-tree", tree, "-p", head)
	if err != nil {
		return snap, err
	}

	remote, _ := defaultRemote(ref.abs)
	var mainRef, mainSHA string
	for _, r := range repostats.MainRefs(remote) {
		if sha, err := git(nil, nil, "rev-parse", "--verify", "-q", r+"^{commit}"); err == nil && sha != "" {
			mainRef, mainSHA = r, sha
			break
		}
	}

	prefix := "refs/checkouts/" + ref.kind + "/" + ref.name + "/"
	var updates strings.Builder
	fmt.Fprintf(&updates, "update %shead %s\n", prefix, head)
	fmt.Fprintf(&updates, "update %ssnapshot %s\n", prefix, snapshot)
	if mainSHA != "" {
		fmt.Fprintf(&updates, "update %smain %s\n", prefix, mainSHA)
	} else {
		fmt.Fprintf(&updates, "delete %smain\n", prefix)
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir", dir, "update-ref", "--stdin")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(updates.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return snap, fmt.Errorf("update the export refs: %w: %s", err, out)
	}
	return checkoutSnapshot{
		ExportRepo: name,
		RefPrefix:  prefix,
		Head:       head,
		MainRef:    mainRef,
		MainSHA:    mainSHA,
		Snapshot:   snapshot,
		Tree:       tree,
		Omitted:    omitted,
	}, nil
}

// largeUntracked returns the untracked files of the checkout at dir that
// are not ignored and are larger than maxSnapshotFile.
func largeUntracked(ctx context.Context, dir string) ([]omittedFile, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("list untracked files: %w", err)
	}
	var big []omittedFile
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Size() > maxSnapshotFile {
			big = append(big, omittedFile{
				Path: p,
				Size: fi.Size(),
			})
		}
	}
	return big, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".index-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// exportPathRE is the pattern of the paths that exportHandler serves:
// the two requests of a smart HTTP fetch.
var exportPathRE = regexp.MustCompile(`^/git/([A-Za-z0-9_][A-Za-z0-9._-]*)\.git/(info/refs|git-upload-pack)$`)

// exportHandler serves fetches from the export repos with git
// http-backend. It refuses pushes, the dumb protocol, and all other
// paths.
func exportHandler() http.Handler {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		log.Printf("export: no git: %v", err)
	}
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Root: "/git",
		Env: []string{
			"GIT_PROJECT_ROOT=" + exportRoot,
			"GIT_HTTP_EXPORT_ALL=1",
		},
		// git needs HOME for its config. The protocol version comes in
		// the Git-Protocol header, which cgi passes as
		// HTTP_GIT_PROTOCOL.
		InheritEnv: []string{"HOME", "PATH"},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := exportPathRE.FindStringSubmatch(r.URL.Path)
		if m == nil || !exportNameRE.MatchString(m[1]) {
			http.NotFound(w, r)
			return
		}
		switch {
		case m[2] == "info/refs" && r.Method == http.MethodGet && r.URL.Query().Get("service") == "git-upload-pack":
		case m[2] == "git-upload-pack" && r.Method == http.MethodPost:
		default:
			http.Error(w, "only fetches", http.StatusForbidden)
			return
		}
		backend.ServeHTTP(w, r)
	})
}
