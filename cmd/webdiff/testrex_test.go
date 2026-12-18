package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startTestRex starts a Rex server of the test only, connects a client
// to it, and makes the client rexc until the test ends. The server has
// its own runtime, config, and state directories, so it does not see
// the sessions of the user. It skips the test if rex is not installed.
func startTestRex(t *testing.T) *rexClient {
	t.Helper()
	if _, err := exec.LookPath("rex"); err != nil {
		t.Skip("rex is not installed")
	}
	// A short path: a Unix socket path has a small limit.
	dir, err := os.MkdirTemp("", "rex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for _, d := range []string{"run", "config", "state"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("rex", "server", "run", "--restore=false", "--state-dir", filepath.Join(dir, "state"))
	cmd.Env = append(os.Environ(),
		"XDG_RUNTIME_DIR="+filepath.Join(dir, "run"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"REX_SERVER=",
	)
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		log.Close()
	})
	socket := filepath.Join(dir, "run", "rex", "server.sock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("the Rex server did not start:\n%s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := newRexClient(socket)
	go c.run(ctx)
	cctx, ccancel := context.WithTimeout(ctx, 10*time.Second)
	defer ccancel()
	if err := c.ensureConnected(cctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	old := rexc
	rexc = c
	t.Cleanup(func() {
		rexc = old
		cancel()
	})
	return c
}
