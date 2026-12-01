package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	cfg, err := parseConfig("# sandbox\nhost slop\nweb http://slop.ts.net:8080/\nbrowser /Applications/Google Chrome.app/x\nrepo Tailscale/corp\nrepo tomhjp/*  # mine\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.host != "slop" || cfg.web != "http://slop.ts.net:8080" || cfg.browser != "/Applications/Google Chrome.app/x" || strings.Join(cfg.repos, ",") != "tailscale/corp,tomhjp/*" {
		t.Errorf("parseConfig = %+v", cfg)
	}
	if cfg, err := parseConfig("repo a/b"); err != nil || cfg.host != "" {
		t.Errorf("config with no host = %+v, %v", cfg, err)
	}
	for _, bad := range []string{
		"host -oProxyCommand=x",
		"host a\nhost b",
		"repo a",
		"repo */b",
		"repo a/b c",
		"url x",
		"web https://x",
		"web http://x/path",
		"web http://u@x",
		"web http://x?q",
		"browser relative",
	} {
		if _, err := parseConfig(bad); err == nil {
			t.Errorf("parseConfig(%q): no error", bad)
		}
	}
}

func TestSandboxName(t *testing.T) {
	vms := `[{"Name":"other","State":"running","ClientTags":{"purpose":"dev"}},
		{"Name":"old","State":"stopped","ClientTags":{"purpose":"llm-sandbox"}},
		{"Name":"tom-llm-sandbox","State":"running","ClientTags":{"purpose":"llm-sandbox"}}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, vms) }))
	defer srv.Close()
	setVar(t, &workstationsURL, srv.URL)

	cfg := &config{}
	if h, err := cfg.sshHost(); err != nil || h != "tom-llm-sandbox" {
		t.Errorf("sshHost = %q, %v", h, err)
	}
	if w, err := cfg.webURL(); err != nil || w != "http://tom-llm-sandbox" {
		t.Errorf("webURL = %q, %v", w, err)
	}
	// The config wins.
	cfg = &config{
		host: "slop",
		web:  "http://100.64.0.1",
	}
	if h, _ := cfg.sshHost(); h != "slop" {
		t.Errorf("sshHost = %q", h)
	}
	if w, _ := cfg.webURL(); w != "http://100.64.0.1" {
		t.Errorf("webURL = %q", w)
	}
	// An ssh alias in the config, and the web UI from the service.
	cfg = &config{
		host: "slop",
	}
	if w, _ := cfg.webURL(); w != "http://tom-llm-sandbox" {
		t.Errorf("webURL = %q", w)
	}

	for _, list := range []string{
		`[]`,
		`[{"Name":"a","State":"running","ClientTags":{"purpose":"llm-sandbox"}},{"Name":"b","State":"running","ClientTags":{"purpose":"llm-sandbox"}}]`,
		`[{"Name":"-oProxyCommand=x","State":"running","ClientTags":{"purpose":"llm-sandbox"}}]`,
	} {
		vms = list
		if h, err := (&config{}).sshHost(); err == nil {
			t.Errorf("sshHost with %s = %q", list, h)
		}
	}
}

func TestChecks(t *testing.T) {
	cfg := &config{
		host:  "slop",
		repos: []string{"tailscale/corp", "tomhjp/*"},
	}
	for repo, ok := range map[string]bool{
		"tailscale/corp":     true,
		"Tailscale/Corp":     true,
		"tomhjp/webdiff":     true,
		"tailscale/other":    false,
		"tailscale/corp/x":   false,
		"../corp":            false,
		"tailscale/corp.git": false,
		"-x/y":               false,
	} {
		if _, err := cfg.checkRepo(repo); (err == nil) != ok {
			t.Errorf("checkRepo(%q) = %v", repo, err)
		}
	}
	for branch, ok := range map[string]bool{
		"tomhjp/fix":  true,
		"v1.2":        true,
		"-f":          false,
		"HEAD":        false,
		"BRANCH":      false,
		"a..b":        false,
		"a b":         false,
		"a;rm":        false,
		"x.lock":      false,
		"refs/heads/": false,
		"":            false,
	} {
		if err := checkBranch(branch); (err == nil) != ok {
			t.Errorf("checkBranch(%q) = %v", branch, err)
		}
	}
	for p, ok := range map[string]bool{
		"/home/ubuntu/ai/wt/corp/fix": true,
		"/":                           true,
		"relative":                    false,
		"/a/../b":                     false,
		"/a/./b":                      false,
		"/a b":                        false,
		"/a'b":                        false,
		"/a$(x)":                      false,
		"/a:1":                        false,
		"/a\nb":                       false,
	} {
		if err := checkPath(p); (err == nil) != ok {
			t.Errorf("checkPath(%q) = %v", p, err)
		}
	}
}

func TestClean(t *testing.T) {
	got := clean("a\x1b]52;c;eA==\x07b\u202ec\td\n\xff")
	want := `a\u001b]52;c;eA==\u0007b\u202ec` + "\td\n" + `\ufffd`
	if got != want {
		t.Errorf("clean = %q, want %q", got, want)
	}
	if got := cleanLine("a\nb\tc"); got != `a\nb c` {
		t.Errorf("cleanLine = %q", got)
	}
}

// testEnv is a sandbox, a GitHub, and a config for aix, all on this
// host. ssh runs the command here, and git@github.com: is a directory.
type testEnv struct {
	cfg     *config
	sandbox string // checkout on the sandbox
	github  string // bare repo for owner/proj
	sshLog  string
	code    string // the code that the user types
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CACHE_HOME", "")
	gitConfig := filepath.Join(tmp, "gitconfig")
	write(t, gitConfig, "[user]\n\tname = T\n\temail = t@example.com\n[init]\n\tdefaultBranch = main\n[url \""+tmp+"/gh/\"]\n\tinsteadOf = git@github.com:\n")
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	e := &testEnv{
		cfg: &config{
			host:  "sandbox",
			repos: []string{"owner/proj"},
		},
		sandbox: filepath.Join(tmp, "sandbox", "proj"),
		github:  filepath.Join(tmp, "gh", "owner", "proj.git"),
		sshLog:  filepath.Join(tmp, "ssh.log"),
		code:    "1234",
	}

	// The fake ssh logs its arguments and runs the command here, as
	// ssh does on the remote host.
	ssh := filepath.Join(tmp, "bin", "ssh")
	write(t, ssh, `#!/bin/sh
printf '%s\n' "$*" | head -n 1 >> `+shellQuote(e.sshLog)+`
while [ $# -gt 0 ]; do
	case "$1" in
	-o|-p|-l|-i) shift 2 ;;
	--) shift; break ;;
	-*) shift ;;
	*) break ;;
	esac
done
shift
exec sh -c "$*"
`)
	os.Chmod(ssh, 0700)
	setVar(t, &sshProgram, ssh)

	tty := filepath.Join(tmp, "tty")
	write(t, tty, e.code+"\n")
	setVar(t, &ttyPath, tty)
	setVar(t, &newCode, func() string { return "1234" })

	git(t, "", "init", "-q", e.sandbox)
	write(t, filepath.Join(e.sandbox, "a"), "1\n")
	git(t, e.sandbox, "add", "a")
	git(t, e.sandbox, "commit", "-q", "-m", "first")
	git(t, "", "init", "-q", "--bare", e.github)
	git(t, e.sandbox, "push", "-q", e.github, "main")
	return e
}

func setVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *testEnv) commit(t *testing.T, msg string) string {
	t.Helper()
	write(t, filepath.Join(e.sandbox, "a"), msg+"\n")
	git(t, e.sandbox, "commit", "-q", "-am", msg)
	return git(t, e.sandbox, "rev-parse", "HEAD")
}

func TestPushAndPull(t *testing.T) {
	e := newTestEnv(t)
	sha := e.commit(t, "second")

	push := func(branch, sha string) error {
		return cmdPush(e.cfg, []string{"owner/proj", branch, e.sandbox, sha})
	}
	if err := push("main", sha); err == nil {
		t.Error("push to main: no error")
	}
	if err := push("feature", strings.Repeat("0", 40)); err == nil || !strings.Contains(err.Error(), "HEAD of") {
		t.Errorf("push of another commit = %v", err)
	}
	if err := cmdPush(e.cfg, []string{"owner/other", "feature", e.sandbox, sha}); err == nil {
		t.Error("push to a repo that the config does not allow: no error")
	}

	// A wrong code stops the push.
	write(t, ttyPath, "9999\n")
	if err := push("feature", sha); err == nil || err.Error() != "stopped" {
		t.Errorf("push with a wrong code = %v", err)
	}
	if out, _ := exec.Command("git", "-C", e.github, "rev-parse", "--verify", "-q", "refs/heads/feature").Output(); len(out) > 0 {
		t.Fatal("the push happened with a wrong code")
	}

	write(t, ttyPath, e.code+"\n")
	if err := push("feature", sha); err != nil {
		t.Fatal(err)
	}
	if got := git(t, e.github, "rev-parse", "refs/heads/feature"); got != sha {
		t.Errorf("feature on GitHub = %s, want %s", got, sha)
	}
	// An amended commit replaces the branch.
	git(t, e.sandbox, "commit", "-q", "--amend", "-m", "second, again")
	sha = git(t, e.sandbox, "rev-parse", "HEAD")
	if err := push("feature", sha); err != nil {
		t.Fatal(err)
	}
	if got := git(t, e.github, "rev-parse", "refs/heads/feature"); got != sha {
		t.Errorf("feature on GitHub = %s, want %s", got, sha)
	}

	// Somebody adds a commit on GitHub, and aix copies it back.
	other := filepath.Join(t.TempDir(), "other")
	git(t, "", "clone", "-q", "-b", "feature", e.github, other)
	write(t, filepath.Join(other, "b"), "b\n")
	git(t, other, "add", "b")
	git(t, other, "commit", "-q", "-m", "from github")
	git(t, other, "push", "-q", "origin", "feature")
	want := git(t, other, "rev-parse", "HEAD")
	if err := cmdPull(e.cfg, []string{"owner/proj", "feature", e.sandbox}); err != nil {
		t.Fatal(err)
	}
	if got := git(t, e.sandbox, "rev-parse", "refs/remotes/github/feature"); got != want {
		t.Errorf("github/feature on the sandbox = %s, want %s", got, want)
	}

	// Each connection to the sandbox turns off all forwarding.
	b, err := os.ReadFile(e.sshLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 4 {
		t.Errorf("only %d ssh connections", len(lines))
	}
	for _, l := range lines {
		for _, want := range []string{"-a ", "-x ", "ForwardAgent=no", "ClearAllForwardings=yes", "ControlPath=none", "BatchMode=yes", "RemoteCommand=none"} {
			if !strings.Contains(l, want) {
				t.Errorf("ssh %q has no %q", l, want)
			}
		}
	}
}

func TestReview(t *testing.T) {
	e := newTestEnv(t)
	head := e.commit(t, "second")

	// The web UI of the sandbox.
	comments := `[
		{"id":"1","file":"","text":"overall"},
		{"id":"2","file":"a","newLine":"1","text":"inline","author":"pi"},
		{"id":"3","file":"a","newLine":"40","text":"not in the diff","outdated":true},
		{"id":"4","file":"a","text":"   "}
	]`
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/review/list":
			if r.URL.Query().Get("path") != e.sandbox {
				http.Error(w, `{"error":"unknown"}`, 404)
				return
			}
			io.WriteString(w, `{"head":"`+head+`","comments":`+comments+`}`)
		case "/api/review/delete":
			var req struct {
				Path string   `json:"path"`
				IDs  []string `json:"ids"`
			}
			if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Path != e.sandbox {
				http.Error(w, "bad", 400)
				return
			}
			deleted = req.IDs
			io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e.cfg.web = srv.URL

	// The fake gh answers from canned files and keeps the body of the
	// POST.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "pull.json"), `{"number":7,"title":"Fix","state":"open","html_url":"https://github.com/owner/proj/pull/7","head":{"sha":"`+head+`"}}`)
	write(t, filepath.Join(dir, "files.json"), `[{"filename":"a","patch":"@@ -1 +1 @@\n-1\n+second"}]`)
	gh := filepath.Join(dir, "gh")
	write(t, gh, `#!/bin/sh
for a; do last="$a"; done
case "$last" in
*/reviews) cat > `+shellQuote(filepath.Join(dir, "posted.json"))+`; echo '{}' ;;
*/files*) cat `+shellQuote(filepath.Join(dir, "files.json"))+` ;;
*/pulls/7) cat `+shellQuote(filepath.Join(dir, "pull.json"))+` ;;
*) echo "unexpected $last" >&2; exit 1 ;;
esac
`)
	os.Chmod(gh, 0700)
	setVar(t, &ghProgram, gh)

	if err := cmdReview(e.cfg, []string{"owner/proj", e.sandbox, "7"}); err != nil {
		t.Fatal(err)
	}
	var posted review
	b, err := os.ReadFile(filepath.Join(dir, "posted.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &posted); err != nil {
		t.Fatal(err)
	}
	if posted.CommitID != head || len(posted.Comments) != 1 || posted.Comments[0].Line != 1 || posted.Comments[0].Side != "RIGHT" {
		t.Errorf("posted = %+v", posted)
	}
	if want := "overall\n\n**`a:40`**\n\nnot in the diff"; posted.Body != want {
		t.Errorf("body = %q, want %q", posted.Body, want)
	}
	// The review is pending: it has no event.
	if strings.Contains(string(b), "event") {
		t.Errorf("the review has an event: %s", b)
	}
	// aix deletes the posted comments on the sandbox.
	if strings.Join(deleted, ",") != "1,2,3" {
		t.Errorf("deleted = %v", deleted)
	}

	// The head of the pull request must be HEAD of the checkout.
	write(t, filepath.Join(dir, "pull.json"), `{"number":7,"state":"open","head":{"sha":"`+strings.Repeat("1", 40)+`"}}`)
	if err := cmdReview(e.cfg, []string{"owner/proj", e.sandbox, "7"}); err == nil {
		t.Error("review of another head: no error")
	}
}

// With a hub in the config, aix review reads and deletes the comments
// with the hub service of wdd.
func TestReviewHub(t *testing.T) {
	e := newTestEnv(t)
	head := e.commit(t, "second")
	var deleted []string
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		var req struct {
			Path string   `json:"path"`
			IDs  []string `json:"ids"`
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Connect-Protocol-Version") != "1" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Path != e.sandbox {
			w.WriteHeader(400)
			io.WriteString(w, `{"code":"invalid_argument","message":"bad"}`)
			return
		}
		switch r.URL.Path {
		case "/webdiff.hub.v1alpha1.HubService/ListComments":
			io.WriteString(w, `{"ref":{"kind":"CHECKOUT_KIND_WORKTREE","name":"proj"},"headSha":"`+head+`","comments":[
				{"id":"u1","source":"COMMENT_SOURCE_USER","text":"overall"},
				{"id":"a1","source":"COMMENT_SOURCE_AGENT","file":"a","newLine":"1","text":"inline","author":"pi"}
			]}`)
		case "/webdiff.hub.v1alpha1.HubService/DeleteComments":
			deleted = req.IDs
			io.WriteString(w, `{"deleted":2}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e.cfg.hub = srv.URL
	// The web UI of the sandbox must not get a request.
	e.cfg.web = "http://127.0.0.1:1"

	dir := t.TempDir()
	write(t, filepath.Join(dir, "pull.json"), `{"number":7,"title":"Fix","state":"open","html_url":"https://github.com/owner/proj/pull/7","head":{"sha":"`+head+`"}}`)
	write(t, filepath.Join(dir, "files.json"), `[{"filename":"a","patch":"@@ -1 +1 @@\n-1\n+second"}]`)
	gh := filepath.Join(dir, "gh")
	write(t, gh, `#!/bin/sh
for a; do last="$a"; done
case "$last" in
*/reviews) cat > `+shellQuote(filepath.Join(dir, "posted.json"))+`; echo '{}' ;;
*/files*) cat `+shellQuote(filepath.Join(dir, "files.json"))+` ;;
*/pulls/7) cat `+shellQuote(filepath.Join(dir, "pull.json"))+` ;;
*) echo "unexpected $last" >&2; exit 1 ;;
esac
`)
	os.Chmod(gh, 0700)
	setVar(t, &ghProgram, gh)

	if err := cmdReview(e.cfg, []string{"owner/proj", e.sandbox, "7"}); err != nil {
		t.Fatal(err)
	}
	var posted review
	b, _ := os.ReadFile(filepath.Join(dir, "posted.json"))
	if err := json.Unmarshal(b, &posted); err != nil {
		t.Fatal(err)
	}
	if posted.CommitID != head || len(posted.Comments) != 1 || posted.Body != "overall" {
		t.Errorf("posted = %+v", posted)
	}
	if strings.Join(deleted, ",") != "u1,a1" {
		t.Errorf("deleted = %v (calls %v)", deleted, calls)
	}
}

func TestParseConfigHub(t *testing.T) {
	for _, tc := range []struct {
		line string
		ok   bool
	}{
		{"hub https://wdd.example.ts.net", true},
		{"hub http://127.0.0.1:9420", true},
		{"hub https://wdd.example.ts.net/path", false},
		{"hub ssh://wdd", false},
		{"hub https://user@wdd", false},
	} {
		_, err := parseConfig(tc.line + "\n")
		if (err == nil) != tc.ok {
			t.Errorf("%q: err %v", tc.line, err)
		}
	}
}

// With -json, aix writes the plan and the code, and reads the code from
// stdin, for the VS Code extension.
func TestJSONMode(t *testing.T) {
	e := newTestEnv(t)
	sha := e.commit(t, "second")
	setVar(t, &jsonOut, true)
	// No terminal: aix must not use it.
	setVar(t, &ttyPath, filepath.Join(t.TempDir(), "none"))

	run := func(answer string, cmd func() error) ([]map[string]any, error) {
		t.Helper()
		var out strings.Builder
		setVar[io.Reader](t, &jsonIn, strings.NewReader(answer))
		setVar[io.Writer](t, &jsonW, &out)
		err := cmd()
		var lines []map[string]any
		dec := json.NewDecoder(strings.NewReader(out.String()))
		for {
			var m map[string]any
			if dec.Decode(&m) != nil {
				break
			}
			lines = append(lines, m)
		}
		return lines, err
	}

	push := func() error { return cmdPush(e.cfg, []string{"owner/proj", "feature", e.sandbox, sha}) }
	if lines, err := run("9999\n", push); err == nil || err.Error() != "stopped" || len(lines) != 1 {
		t.Errorf("push with a wrong code = %v, %v", lines, err)
	}
	lines, err := run(e.code+"\n", push)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0]["code"] != e.code || lines[0]["action"] != "push" || lines[1]["result"] == nil {
		t.Fatalf("lines = %v", lines)
	}
	plan := lines[0]["plan"].(map[string]any)
	if plan["repo"] != "owner/proj" || plan["head"] != sha || plan["count"] != float64(1) || plan["old"] != "" || plan["base"] != "main" {
		t.Errorf("plan = %v", plan)
	}
	if got := git(t, e.github, "rev-parse", "refs/heads/feature"); got != sha {
		t.Errorf("feature on GitHub = %s, want %s", got, sha)
	}

	// info suggests the arguments of push.
	git(t, e.sandbox, "remote", "add", "origin", "git@github.com:Owner/proj.git")
	git(t, e.sandbox, "checkout", "-q", "-b", "tomhjp/fix")
	lines, err = run("", func() error { return cmdInfo(e.cfg, []string{e.sandbox}) })
	if err != nil {
		t.Fatal(err)
	}
	if res := lines[0]["result"].(map[string]any); res["repo"] != "owner/proj" || res["branch"] != "tomhjp/fix" || res["head"] != sha {
		t.Errorf("info = %v", res)
	}
	git(t, e.sandbox, "remote", "set-url", "origin", "git@github.com:other/proj.git")
	if _, err := run("", func() error { return cmdInfo(e.cfg, []string{e.sandbox}) }); err == nil {
		t.Error("info of a repo that the config does not allow: no error")
	}
}

func TestBuildReviewRanges(t *testing.T) {
	f := parsePatch("@@ -1,3 +1,4 @@\n a\n-b\n+c\n+d\n e\n@@ -10,2 +11,2 @@\n x\n-y\n+z\n")
	files := map[string]pullFile{"f": f}
	r := buildReview([]reviewComment{
		{File: "f", NewLine: "2-3", Text: "one hunk"},
		{File: "f", NewLine: "3-12", Text: "two hunks"},
		{File: "f", OldLine: "2", Text: "removed"},
	}, files)
	if len(r.Comments) != 3 {
		t.Fatalf("comments = %+v", r.Comments)
	}
	if c := r.Comments[0]; c.StartLine != 2 || c.Line != 3 {
		t.Errorf("one hunk = %+v", c)
	}
	if c := r.Comments[1]; c.StartLine != 0 || c.Line != 12 || !strings.HasPrefix(c.Body, "Lines 3-12:") {
		t.Errorf("two hunks = %+v", c)
	}
	if c := r.Comments[2]; c.Side != "LEFT" || c.Line != 2 {
		t.Errorf("removed = %+v", c)
	}
}
