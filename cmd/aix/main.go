// Command aix is the laptop side of webdiff. It does the actions that
// need the credentials of the laptop: a push to GitHub, a fetch from
// GitHub, and a review on GitHub. It also opens the web UI of the
// sandbox in an isolated browser, and opens a checkout of the sandbox
// in an editor or in a shell.
//
// The sandbox is not trusted (see docs/security.md). The diff page on
// the sandbox shows aix commands, and the user copies a command to a
// terminal on the laptop. Thus each argument can come from an attacker.
// aix obeys these rules:
//
//   - The sandbox and the GitHub repos come only from the config file
//     on the laptop, or, with no host in the config, from the
//     workstations service of corp. No argument, flag, or environment
//     variable of aix can change them.
//   - aix checks each argument against a strict pattern.
//   - Before an action, aix shows facts that it got on the laptop, and
//     the user must give a random code. Text in a paste or a pipe
//     cannot know it.
//   - aix removes control characters from text before it shows it.
//   - Connections to the sandbox give it no credentials of the laptop.
//
// With -json, aix writes JSON lines for the VS Code extension: the plan
// and the code, and then the result. It reads the code from stdin. The
// extension shows the plan in a dialog and gives the code when the user
// clicks.
//
// aix uses only the standard library, git, ssh, and gh.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
)

const usage = `usage: aix [-json] <command>
  aix push <owner/name> <branch> <dir> <sha>   push HEAD of <dir> on the sandbox to GitHub
  aix pull <owner/name> <branch> <dir>         copy a GitHub branch to <dir> on the sandbox
  aix review <owner/name> <dir> [<pr>]         post the comments of <dir> as a pending review
  aix browse                                   open the web UI of the sandbox in an isolated browser
  aix open <zed|code> <path>[:<line>]          open a path of the sandbox in an editor
  aix ssh <dir>                                open a shell in <dir> on the sandbox
  aix info <dir>                               show the GitHub repo, branch, and HEAD of <dir>
  aix where                                    show the sandbox

The config file is ~/.config/aix/config:
  host <ssh host of the sandbox>     (optional: else aix finds your LLM sandbox VM)
  web <http://host[:port]>           (optional: the web UI of the sandbox)
  browser <path>                     (optional: a Chromium-based browser for aix browse)
  hub <https://host[:port]>          (optional: wdd; aix review then reads the comments there)
  repo <owner/name or owner/*>       (one line for each GitHub repo that aix can use)
`

// jsonOut tells that aix writes JSON lines for the VS Code extension.
var jsonOut bool

// jsonIn and jsonW are the input and the output of the JSON lines.
// Tests change them.
var (
	jsonIn io.Reader = os.Stdin
	jsonW  io.Writer = os.Stdout
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		if jsonOut {
			fmt.Fprintln(os.Stderr, cleanLine(err.Error()))
		} else {
			fmt.Fprintln(os.Stderr, "aix:", clean(err.Error()))
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == "-json" {
		jsonOut, args = true, args[1:]
	}
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("no command")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "push":
		return cmdPush(cfg, args)
	case "pull":
		return cmdPull(cfg, args)
	case "review":
		return cmdReview(cfg, args)
	case "browse":
		return cmdBrowse(cfg, args)
	case "open":
		return cmdOpen(cfg, args)
	case "ssh":
		return cmdSSH(cfg, args)
	case "info":
		return cmdInfo(cfg, args)
	case "where":
		return cmdWhere(cfg, args)
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", cmd)
}

// config is the config of aix, from ~/.config/aix/config.
type config struct {
	// host is the ssh destination of the sandbox, or "" to find it
	// with the workstations service.
	host string
	// web is the base URL of the web UI of the sandbox, or "" for
	// http://<the name of the sandbox>/.
	web string
	// browser is the path of a Chromium-based browser, or "".
	browser string
	// hub is the base URL of wdd, the trusted server of the split
	// (docs/split/README.md), or "". With a hub, aix review reads the
	// review comments from wdd, which has the drafts of the user.
	hub string
	// repos are the GitHub repos that aix can use, as "owner/name" or
	// "owner/*", in lower case.
	repos []string

	// found is the name of the sandbox from the workstations service,
	// after sandboxName found it.
	found string
}

func loadConfig() (*config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, ".config", "aix", "config")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the config: %w (see aix with no arguments)", err)
	}
	cfg, err := parseConfig(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func parseConfig(s string) (*config, error) {
	cfg := &config{}
	for line := range strings.Lines(s) {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// The value is the rest of the line: a path of a browser can
		// have spaces. The other values cannot.
		k, v := line, ""
		if i := strings.IndexAny(line, " \t"); i >= 0 {
			k, v = line[:i], strings.TrimSpace(line[i:])
		}
		if v == "" || (k != "browser" && strings.ContainsAny(v, " \t")) {
			return nil, fmt.Errorf("bad line %q", line)
		}
		switch k {
		case "host":
			if cfg.host != "" || !hostRE.MatchString(v) {
				return nil, fmt.Errorf("bad host %q", v)
			}
			cfg.host = v
		case "web":
			u, err := url.Parse(v)
			if err != nil || cfg.web != "" || u.Scheme != "http" || !webHostRE.MatchString(u.Host) ||
				u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
				return nil, fmt.Errorf("bad web %q: use http://host or http://host:port", v)
			}
			cfg.web = "http://" + u.Host
		case "hub":
			u, err := url.Parse(v)
			if err != nil || cfg.hub != "" || (u.Scheme != "https" && u.Scheme != "http") || !webHostRE.MatchString(u.Host) ||
				u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
				return nil, fmt.Errorf("bad hub %q: use https://host or https://host:port", v)
			}
			cfg.hub = u.Scheme + "://" + u.Host
		case "browser":
			if cfg.browser != "" || !filepath.IsAbs(v) {
				return nil, fmt.Errorf("bad browser %q: use an absolute path", v)
			}
			cfg.browser = v
		case "repo":
			owner, name, _ := strings.Cut(v, "/")
			if !repoRE.MatchString(v) && !(repoRE.MatchString(owner+"/x") && name == "*") {
				return nil, fmt.Errorf("bad repo %q", v)
			}
			cfg.repos = append(cfg.repos, strings.ToLower(v))
		default:
			return nil, fmt.Errorf("unknown setting %q", k)
		}
	}
	return cfg, nil
}

var (
	hostRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]*$`)
	webHostRE = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9.-]*|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?$`)
	repoRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	branchRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]{0,199}$`)
	pathRE    = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]*$`)
	shaRE     = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	prRE      = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	lineRE    = regexp.MustCompile(`^[1-9][0-9]{0,6}$`)
)

// workstationsURL is the list of the corp VMs of the user. Tests change
// it.
var workstationsURL = "https://workstations.corp.ts.net/json"

// sandboxName returns the name of the LLM sandbox VM of the user, from
// the workstations service of corp. The laptop asks the service, so the
// sandbox does not select it.
func (cfg *config) sandboxName() (string, error) {
	if cfg.found != "" {
		return cfg.found, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, workstationsURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("find the sandbox: %w (or set host in the config)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("find the sandbox: %s answered %s", workstationsURL, resp.Status)
	}
	var vms []struct {
		Name       string
		State      string
		ClientTags map[string]string
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&vms); err != nil {
		return "", fmt.Errorf("find the sandbox: %w", err)
	}
	var names []string
	for _, vm := range vms {
		if vm.ClientTags["purpose"] == "llm-sandbox" && vm.State == "running" {
			names = append(names, vm.Name)
		}
	}
	if len(names) != 1 {
		return "", fmt.Errorf("find the sandbox: %d running LLM sandbox VMs (%s); set host in the config", len(names), strings.Join(names, ", "))
	}
	if !hostRE.MatchString(names[0]) || !webHostRE.MatchString(names[0]) {
		return "", fmt.Errorf("find the sandbox: bad name %q", names[0])
	}
	cfg.found = names[0]
	return cfg.found, nil
}

// sshHost returns the ssh destination of the sandbox.
func (cfg *config) sshHost() (string, error) {
	if cfg.host != "" {
		return cfg.host, nil
	}
	return cfg.sandboxName()
}

// webURL returns the base URL of the web UI of the sandbox, with no
// slash at the end.
func (cfg *config) webURL() (string, error) {
	if cfg.web != "" {
		return cfg.web, nil
	}
	name, err := cfg.sandboxName()
	if err != nil && cfg.host != "" && webHostRE.MatchString(cfg.host) {
		name, err = cfg.host, nil
	}
	if err != nil {
		return "", err
	}
	return "http://" + name, nil
}

// checkRepo returns repo in lower case if it is a GitHub repo of the
// config.
func (cfg *config) checkRepo(repo string) (string, error) {
	if !repoRE.MatchString(repo) {
		return "", fmt.Errorf("bad GitHub repo %q", repo)
	}
	repo = strings.ToLower(repo)
	owner, _, _ := strings.Cut(repo, "/")
	for _, r := range cfg.repos {
		if r == repo || r == owner+"/*" {
			return repo, nil
		}
	}
	return "", fmt.Errorf("the config does not allow the GitHub repo %s", repo)
}

func checkBranch(branch string) error {
	// The diff page puts BRANCH in a command when it does not know the
	// branch, and the user must change it.
	if !branchRE.MatchString(branch) || branch == "HEAD" || branch == "BRANCH" ||
		exec.Command("git", "check-ref-format", "refs/heads/"+branch).Run() != nil {
		return fmt.Errorf("bad branch name %q", branch)
	}
	return nil
}

// checkPath returns an error if p is not a plain absolute path.
func checkPath(p string) error {
	if len(p) > 4096 || !pathRE.MatchString(p) {
		return fmt.Errorf("bad path %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("bad path %q", p)
		}
	}
	return nil
}

// clean returns s with each control and format character, for example
// an escape or a bidi override, as \u followed by its code. Newlines
// and tabs stay.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// cleanLine is clean, and also changes newlines and tabs.
func cleanLine(s string) string {
	return strings.NewReplacer("\n", `\n`, "\t", " ").Replace(clean(s))
}

// ttyPath is the terminal that confirm uses. Tests change it.
var ttyPath = "/dev/tty"

// newCode returns the code that the user gives to confirm. Tests
// change it.
var newCode = func() string {
	n, err := rand.Int(rand.Reader, big.NewInt(9000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprint(1000 + n.Int64())
}

// confirm asks the user to confirm action, with a random code. A random
// code stops an answer that was in the paste of the command, or in a
// pipe. On a terminal, show writes the plan, and the user types the
// code on the terminal (not stdin). With -json, confirm writes the plan
// and the code as JSON, and reads the code from stdin.
func confirm(action string, plan any, show func()) error {
	code := newCode()
	var in io.Reader
	if jsonOut {
		if err := json.NewEncoder(jsonW).Encode(map[string]any{
			"action": action,
			"plan":   plan,
			"code":   code,
		}); err != nil {
			return err
		}
		in = jsonIn
	} else {
		show()
		r, err := os.Open(ttyPath)
		if err != nil {
			return fmt.Errorf("open the terminal to ask: %w", err)
		}
		defer r.Close()
		w, err := os.OpenFile(ttyPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return fmt.Errorf("open the terminal to ask: %w", err)
		}
		defer w.Close()
		fmt.Fprintf(w, "\nType %s to %s, or press Enter to stop: ", code, action)
		in = r
	}
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != code {
		return errors.New("stopped")
	}
	return nil
}

// done reports the result of a command: with -json as JSON, else as
// text.
func done(result any, text string) error {
	if jsonOut {
		return json.NewEncoder(jsonW).Encode(map[string]any{
			"result": result,
		})
	}
	fmt.Println(text)
	return nil
}

// sshProgram is the ssh program. Tests change it.
var sshProgram = "ssh"

// sshArgs are the options of each ssh connection to the sandbox. They
// come before the options in ~/.ssh/config, so they win. The sandbox
// gets nothing of the laptop: no agent, no X11, no port forwards, no
// environment, and no shared connection that could have them.
var sshArgs = []string{
	"-a",
	"-x",
	"-o", "ForwardAgent=no",
	"-o", "ForwardX11=no",
	"-o", "ClearAllForwardings=yes",
	"-o", "ControlMaster=no",
	"-o", "ControlPath=none",
	"-o", "PermitLocalCommand=no",
	"-o", "RemoteCommand=none",
	"-o", "SendEnv=-*",
}

// capBuffer keeps the first 64 KiB that are written to it, so that a
// flood of stderr from the sandbox cannot use all the memory.
type capBuffer struct {
	strings.Builder
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if n := 64<<10 - b.Len(); n > 0 {
		b.Builder.Write(p[:min(len(p), n)])
	}
	return len(p), nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sshOutput runs the shell command script on the sandbox and returns
// its output. It returns an error if the output is more than max bytes.
func sshOutput(host, script string, max int64) ([]byte, error) {
	args := append(append([]string{}, sshArgs...), "-o", "BatchMode=yes", "--", host, script)
	cmd := exec.Command(sshProgram, args...)
	var stderr capBuffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(out, max+1))
	if int64(len(data)) > max {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, fmt.Errorf("the sandbox sent more than %d bytes", max)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("ssh %s: %v: %s", host, err, strings.TrimSpace(stderr.String()))
	}
	return data, rerr
}

// sandboxHTTP is the HTTP client for the web UI of the sandbox. It does
// not follow redirects: a redirect could send the request to a host
// that only the laptop can reach.
var sandboxHTTP = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// sandboxAPI calls the API of the web UI of the sandbox. With a body,
// it is a POST of JSON. It decodes the JSON response into out.
func sandboxAPI(cfg *config, path string, q url.Values, body, out any) error {
	base, err := cfg.webURL()
	if err != nil {
		return err
	}
	u := base + path + "?" + q.Encode()
	var resp *http.Response
	if body == nil {
		resp, err = sandboxHTTP.Get(u)
	} else {
		b, merr := json.Marshal(body)
		if merr != nil {
			return merr
		}
		resp, err = sandboxHTTP.Post(u, "application/json", strings.NewReader(string(b)))
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		return fmt.Errorf("%s %s: %s %s", base, path, resp.Status, e.Error)
	}
	return json.Unmarshal(data, out)
}

// hubAPI calls a method of the hub service of wdd with the Connect
// protocol in JSON: a POST of the request, and the response in the body.
// It decodes the response into out.
func hubAPI(cfg *config, method string, body, out any) error {
	if cfg.hub == "" {
		return errors.New("no hub in the config")
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	u := cfg.hub + "/webdiff.hub.v1alpha1.HubService/" + method
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := sandboxHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		json.Unmarshal(data, &e)
		return fmt.Errorf("%s: %s %s: %s", u, resp.Status, e.Code, clean(e.Message))
	}
	return json.Unmarshal(data, out)
}

// cache is a bare repo on the laptop for one GitHub repo. git fetches
// the commits of the sandbox and of GitHub into it, and pushes from it.
// The checkouts of the user do not change. It is safe to delete it.
type cache struct {
	dir  string
	host string
	repo string
}

func openCache(cfg *config, repo string) (*cache, error) {
	host, err := cfg.sshHost()
	if err != nil {
		return nil, err
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	c := &cache{
		dir:  filepath.Join(base, "aix", filepath.FromSlash(repo)+".git"),
		host: host,
		repo: repo,
	}
	if _, err := os.Stat(filepath.Join(c.dir, "HEAD")); err != nil {
		if err := os.MkdirAll(c.dir, 0700); err != nil {
			return nil, err
		}
		if _, err := c.git("init", "--bare", "-q"); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// github is the URL of the GitHub repo. Change it with
// url.<base>.insteadOf in the git config of the laptop.
func (c *cache) github() string {
	return "git@github.com:" + c.repo + ".git"
}

// sandbox is the git URL of dir on the sandbox.
func (c *cache) sandbox(dir string) string {
	return c.host + ":" + dir
}

// git runs git in the cache with the credentials of the laptop. Use it
// only for GitHub and for the cache itself.
func (c *cache) git(args ...string) (string, error) {
	return c.run(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), args...)
}

// sandboxGit runs git in the cache for a fetch from or a push to the
// sandbox. git uses only ssh with sshArgs, and no credential helpers.
// It checks the objects from the sandbox.
func (c *cache) sandboxGit(args ...string) (string, error) {
	ssh := []string{shellQuote(sshProgram)}
	for _, a := range sshArgs {
		ssh = append(ssh, shellQuote(a))
	}
	ssh = append(ssh, "-o", "BatchMode=yes")
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
		"GIT_SSH_COMMAND="+strings.Join(ssh, " "),
		"GIT_SSH_VARIANT=ssh",
	)
	cfg := []string{
		"-c", "credential.helper=",
		"-c", "core.askPass=",
		"-c", "protocol.allow=never",
		"-c", "protocol.ssh.allow=always",
		"-c", "transfer.fsckObjects=true",
	}
	return c.run(env, append(cfg, args...)...)
}

func (c *cache) run(env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", c.dir}, args...)...)
	cmd.Env = env
	var stderr capBuffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// remoteState returns the default branch of the GitHub repo, and the
// SHA of branch on GitHub, or "" if GitHub does not have branch.
func (c *cache) remoteState(branch string) (def, old string, err error) {
	out, err := c.git("ls-remote", "--symref", c.github(), "HEAD", "refs/heads/"+branch)
	if err != nil {
		return "", "", err
	}
	for line := range strings.Lines(out) {
		left, ref, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if b, ok := strings.CutPrefix(left, "ref: refs/heads/"); ok && ref == "HEAD" {
			def = b
		}
		if ref == "refs/heads/"+branch {
			old = left
		}
	}
	if def == "" {
		return "", "", errors.New("GitHub did not report a default branch")
	}
	return def, old, nil
}

const (
	maxCommits = 50
	maxFiles   = 200
)

type commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

type changedFile struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

// pushPlan is what aix push shows before the push. The commits and the
// files come from git on the laptop. Text from the sandbox is cleaned.
type pushPlan struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Old is the SHA of the branch on GitHub, or "" for a new branch.
	Old  string `json:"old"`
	Head string `json:"head"`
	Host string `json:"host"`
	Dir  string `json:"dir"`
	// Base is the default branch of the repo.
	Base    string        `json:"base"`
	Count   int           `json:"count"`
	Commits []commit      `json:"commits"`
	Files   []changedFile `json:"files"`
	// MoreFiles is the number of files that Files does not have.
	MoreFiles int `json:"moreFiles"`
	// Workflows tells that the commits change files in .github/.
	Workflows bool `json:"workflows"`
}

// cmdPush pushes HEAD of dir on the sandbox to branch of repo on
// GitHub. HEAD must be sha. It shows the commits and the files that
// the push sends, as git on the laptop finds them, and asks first.
func cmdPush(cfg *config, args []string) error {
	if len(args) != 4 {
		return errors.New("usage: aix push <owner/name> <branch> <dir> <sha>")
	}
	branch, dir, sha := args[1], args[2], args[3]
	repo, err := cfg.checkRepo(args[0])
	if err != nil {
		return err
	}
	if err := checkBranch(branch); err != nil {
		return err
	}
	if err := checkPath(dir); err != nil {
		return err
	}
	if !shaRE.MatchString(sha) {
		return fmt.Errorf("bad commit %q", sha)
	}
	c, err := openCache(cfg, repo)
	if err != nil {
		return err
	}
	def, old, err := c.remoteState(branch)
	if err != nil {
		return err
	}
	if branch == def || branch == "main" || branch == "master" {
		return fmt.Errorf("aix does not push to %s", branch)
	}
	// Get the default branch first, so that the fetch from the sandbox
	// sends only the new objects.
	if _, err := c.git("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", c.github(), "+refs/heads/"+def+":refs/aix/base"); err != nil {
		return err
	}
	if _, err := c.sandboxGit("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", c.sandbox(dir), "+HEAD:refs/aix/head"); err != nil {
		return err
	}
	head, err := c.git("rev-parse", "refs/aix/head")
	if err != nil {
		return err
	}
	if head != sha {
		return fmt.Errorf("HEAD of %s is %s, not %s; look at the new commits first", dir, head, sha)
	}
	plan := pushPlan{
		Repo:   repo,
		Branch: branch,
		Old:    old,
		Head:   sha,
		Host:   c.host,
		Dir:    dir,
		Base:   def,
	}
	rng := "refs/aix/base.." + sha
	count, err := c.git("rev-list", "--count", rng)
	if err != nil {
		return err
	}
	fmt.Sscan(count, &plan.Count)
	if plan.Count == 0 {
		return fmt.Errorf("%s has no commits that are not in %s", sha, def)
	}
	log, err := c.git("log", "-n", fmt.Sprint(maxCommits), "--format=%h%x09%s", rng)
	if err != nil {
		return err
	}
	for line := range strings.Lines(log) {
		h, s, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t")
		plan.Commits = append(plan.Commits, commit{
			SHA:     h,
			Subject: cleanLine(s),
		})
	}
	files, err := c.git("-c", "core.quotePath=true", "diff", "--name-status", "--no-renames", "refs/aix/base..."+sha)
	if err != nil {
		return err
	}
	for line := range strings.Lines(files) {
		st, p, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t")
		if strings.HasPrefix(strings.TrimPrefix(p, `"`), ".github/") {
			plan.Workflows = true
		}
		if len(plan.Files) == maxFiles {
			plan.MoreFiles++
			continue
		}
		plan.Files = append(plan.Files, changedFile{
			Status: st,
			Path:   cleanLine(p),
		})
	}

	err = confirm("push", plan, func() {
		fmt.Printf("Push to GitHub\n  repo:    %s\n", repo)
		if old == "" {
			fmt.Printf("  branch:  %s (new)\n", branch)
		} else {
			fmt.Printf("  branch:  %s (replaces %.12s)\n", branch, old)
		}
		fmt.Printf("  commit:  %s, HEAD of %s:%s\n\n%d commits after %s:\n", sha, c.host, dir, plan.Count, def)
		for _, cm := range plan.Commits {
			fmt.Printf("    %s %s\n", cm.SHA, cm.Subject)
		}
		if n := plan.Count - len(plan.Commits); n > 0 {
			fmt.Printf("    ... and %d more\n", n)
		}
		fmt.Println("\nFiles:")
		for _, f := range plan.Files {
			fmt.Printf("    %s %s\n", f.Status, f.Path)
		}
		if plan.MoreFiles > 0 {
			fmt.Printf("    ... and %d more\n", plan.MoreFiles)
		}
		if plan.Workflows {
			fmt.Println("\nWARNING: the commits change files in .github/. GitHub can run the workflows of the branch with the secrets of the repo.")
		}
	})
	if err != nil {
		return err
	}
	// The lease makes sure that the push replaces the commit that aix
	// showed, or makes a new branch.
	if _, err := c.git("push", "--quiet", "--force-with-lease=refs/heads/"+branch+":"+old, c.github(), sha+":refs/heads/"+branch); err != nil {
		return err
	}
	compare := fmt.Sprintf("https://github.com/%s/compare/%s...%s", repo, def, branch)
	return done(map[string]any{
		"repo":       repo,
		"branch":     branch,
		"head":       sha,
		"compareURL": compare,
	}, "Pushed. "+compare)
}

// cmdPull copies branch of repo from GitHub to the ref
// refs/remotes/github/<branch> of dir on the sandbox.
func cmdPull(cfg *config, args []string) error {
	if len(args) != 3 {
		return errors.New("usage: aix pull <owner/name> <branch> <dir>")
	}
	branch, dir := args[1], args[2]
	repo, err := cfg.checkRepo(args[0])
	if err != nil {
		return err
	}
	if err := checkBranch(branch); err != nil {
		return err
	}
	if err := checkPath(dir); err != nil {
		return err
	}
	c, err := openCache(cfg, repo)
	if err != nil {
		return err
	}
	def, _, err := c.remoteState(branch)
	if err != nil {
		return err
	}
	// The default branch gives the push to the sandbox commits that the
	// sandbox probably has, so that the push sends only the new objects.
	if _, err := c.git("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", c.github(), "+refs/heads/"+def+":refs/aix/base", "+refs/heads/"+branch+":refs/aix/pull"); err != nil {
		return err
	}
	line, err := c.git("log", "-1", "--format=%H%x09%s", "refs/aix/pull")
	if err != nil {
		return err
	}
	sha, subject, _ := strings.Cut(line, "\t")
	ref := "refs/remotes/github/" + branch
	plan := map[string]any{
		"repo":    repo,
		"branch":  branch,
		"head":    sha,
		"subject": cleanLine(subject),
		"host":    c.host,
		"dir":     dir,
		"ref":     ref,
	}
	err = confirm("copy", plan, func() {
		fmt.Printf("Copy from GitHub to the sandbox\n  from:    %s branch %s\n  commit:  %s %s\n  to:      %s:%s, as %s\n",
			repo, branch, sha, cleanLine(subject), c.host, dir, ref)
	})
	if err != nil {
		return err
	}
	if _, err := c.sandboxGit("-c", "push.negotiate=true", "push", "--quiet", "--force", c.sandbox(dir), sha+":"+ref); err != nil {
		return err
	}
	return done(plan, "Copied. On the sandbox: git merge --ff-only github/"+branch)
}

// infoScript writes the facts that cmdInfo needs, one on each line,
// with a tag first.
const infoScript = `echo "head $(git rev-parse --verify -q HEAD)"
echo "branch $(git symbolic-ref --short -q HEAD)"
git remote -v | while read -r name url kind; do
	[ "$kind" = "(fetch)" ] && echo "remote $name $url"
done
true
`

// cmdInfo shows the GitHub repo, the current branch, and HEAD of dir on
// the sandbox. The VS Code extension uses it to suggest the arguments
// of push and pull. The sandbox tells the values, so they are only
// suggestions: push and pull make their own checks.
func cmdInfo(cfg *config, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aix info <dir>")
	}
	dir := args[0]
	if err := checkPath(dir); err != nil {
		return err
	}
	host, err := cfg.sshHost()
	if err != nil {
		return err
	}
	out, err := sshOutput(host, "cd "+shellQuote(dir)+" || exit\n"+infoScript, 1<<20)
	if err != nil {
		return err
	}
	var head, branch string
	remotes := map[string]string{}
	var names []string
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && f[0] == "head":
			head = f[1]
		case len(f) == 2 && f[0] == "branch":
			branch = f[1]
		case len(f) == 3 && f[0] == "remote":
			names = append(names, f[1])
			remotes[f[1]] = f[2]
		}
	}
	if !shaRE.MatchString(head) {
		return fmt.Errorf("%s on the sandbox has no commits", dir)
	}
	if checkBranch(branch) != nil {
		branch = ""
	}
	name := "origin"
	if _, ok := remotes[name]; !ok {
		if len(names) != 1 {
			return fmt.Errorf("cannot tell the GitHub repo of %s: it has no remote origin", dir)
		}
		name = names[0]
	}
	repo, err := cfg.checkRepo(gitHubRepo(remotes[name]))
	if err != nil {
		return err
	}
	return done(map[string]any{
		"repo":   repo,
		"branch": branch,
		"head":   head,
		"host":   host,
	}, fmt.Sprintf("repo:    %s\nbranch:  %s\nhead:    %s", repo, branch, head))
}

// gitHubRepo returns the last two segments of the path of the remote
// URL remote, for example "owner/name" of
// "git@github.com:owner/name.git".
func gitHubRepo(remote string) string {
	p := remote
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		p = u.Path
	} else if i := strings.Index(remote, ":"); i > 0 && !strings.Contains(remote[:i], "/") {
		p = remote[i+1:]
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(p, "/"), ".git"), "/")
	if len(parts) < 2 {
		return remote
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// cmdWhere shows the sandbox: its ssh host and its web UI.
func cmdWhere(cfg *config, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: aix where")
	}
	host, err := cfg.sshHost()
	if err != nil {
		return err
	}
	web, err := cfg.webURL()
	if err != nil {
		return err
	}
	return done(map[string]any{
		"host": host,
		"web":  web,
	}, fmt.Sprintf("ssh host: %s\nweb:      %s/", host, web))
}

// cmdOpen opens path on the sandbox in Zed or VS Code.
func cmdOpen(cfg *config, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: aix open <zed|code> <path>[:<line>]")
	}
	p, line := args[1], ""
	if i := strings.LastIndex(p, ":"); i >= 0 {
		p, line = p[:i], p[i+1:]
		if !lineRE.MatchString(line) {
			return fmt.Errorf("bad line %q", line)
		}
		line = ":" + line
	}
	if err := checkPath(p); err != nil {
		return err
	}
	host, err := cfg.sshHost()
	if err != nil {
		return err
	}
	var u string
	switch args[0] {
	case "zed":
		u = "zed://ssh/" + host + p + line
	case "code":
		u = "vscode://vscode-remote/ssh-remote+" + host + p + line
	default:
		return fmt.Errorf("unknown editor %q", args[0])
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, u).Run()
}

// cmdSSH opens a shell in dir on the sandbox.
func cmdSSH(cfg *config, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aix ssh <dir>")
	}
	if err := checkPath(args[0]); err != nil {
		return err
	}
	host, err := cfg.sshHost()
	if err != nil {
		return err
	}
	a := append(append([]string{}, sshArgs...), "-t", "--", host, "cd "+shellQuote(args[0])+` && exec "$SHELL" -l`)
	cmd := exec.Command(sshProgram, a...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
