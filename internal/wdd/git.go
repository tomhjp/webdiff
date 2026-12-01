package wdd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// The git commands of wdd run on objects from the sandbox, which are
// not trusted (docs/split/README.md, S4). The config is the config of the
// workstation and of the mirror, which wdd writes. These settings also
// stop what the sandbox could do with its data:
//
//   - no hooks;
//   - only HTTP and HTTPS, so a fetch cannot run ssh, ext, or file;
//   - no redirects, so the sandbox cannot send a fetch to another host;
//   - no credentials and no prompts;
//   - checks of each object that comes in;
//   - a fetch that stops if it gets no data.
//
// The -c settings also go to the git processes that git starts, for
// example the fetch of a missing blob of the partial clone, in
// GIT_CONFIG_PARAMETERS.
var gitSafety = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "protocol.allow=never",
	"-c", "protocol.http.allow=always",
	"-c", "protocol.https.allow=always",
	"-c", "http.followRedirects=false",
	"-c", "http.lowSpeedLimit=1000",
	"-c", "http.lowSpeedTime=60",
	"-c", "credential.helper=",
	"-c", "transfer.fsckObjects=true",
	"-c", "fetch.fsckObjects=true",
	"-c", "diff.external=",
}

// gitEnv returns the environment of the git commands. It removes the
// GIT_ variables of the wdd process, so that only the caller sets
// them. globalConfig, if not "", replaces the global config.
func gitEnv(globalConfig string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
	if globalConfig != "" {
		env = append(env, "GIT_CONFIG_GLOBAL="+globalConfig)
	}
	return append(env, extra...)
}

// runGit runs git in dir with the safety settings. It returns the
// output without the final newline.
func (s *Server) runGit(ctx context.Context, dir string, stdin []byte, extraEnv []string, args ...string) (string, error) {
	out, err := s.runGitBytes(ctx, dir, stdin, extraEnv, args...)
	return strings.TrimRight(string(out), "\n"), err
}

func (s *Server) runGitBytes(ctx context.Context, dir string, stdin []byte, extraEnv []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, gitSafety...), args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv(s.cfg.GitConfig, extraEnv...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
