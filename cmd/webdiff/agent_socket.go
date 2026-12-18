package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// The agent API is the API that the agents on the sandbox use (the
// webdiff-review skill and ~/AGENTS.md): review comments, worktree
// create and remove, and the history text. It is on a Unix socket, so
// that it needs no network listener (docs/split/README.md, S9). Only
// the user of the sandbox can open the socket, and the agents run as
// that user, so the socket gives them nothing that they do not have.
// The URLs in the replies start with -web-url, the web UI of wdd.
//
//	curl --unix-socket ~/.cache/webdiff/agent.sock http://agent/api/review/diff?path=$PWD

// agentHandler returns the handler of the agent API.
func agentHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/review/add", handleReviewAdd)
	mux.HandleFunc("/api/review/diff", handleReviewDiff)
	mux.HandleFunc("/api/review/list", handleReviewList)
	mux.HandleFunc("/api/review/delete", handleReviewDelete)
	mux.HandleFunc("/api/worktrees/create", handleWorktreeCreate)
	mux.HandleFunc("/api/worktrees/remove", handleWorktreeRemove)
	mux.HandleFunc("/history/", handleHistory)
	return mux
}

// startAgentSocket serves the agent API on the Unix socket path. It
// replaces a socket that an earlier webdiff left.
func startAgentSocket(path string, errCh chan<- error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fmt.Fprintln(os.Stderr, "agent socket:", err)
		os.Exit(1)
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent socket %s: %v\n", path, err)
		os.Exit(1)
	}
	if err := os.Chmod(path, 0600); err != nil {
		fmt.Fprintf(os.Stderr, "agent socket %s: %v\n", path, err)
		os.Exit(1)
	}
	fmt.Printf("Agent API on %s\n", path)
	srv := &http.Server{
		Handler:           agentHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { errCh <- srv.Serve(ln) }()
}
