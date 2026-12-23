package main

import (
	"flag"
	"maps"
	"slices"
	"testing"
)

func TestParseAskRepos(t *testing.T) {
	got := parseAskRepos(" corp, oss=tailscale ,tailscale,tb,, x = y ")
	want := map[string]string{
		"corp":      "corp",
		"oss":       "tailscale",
		"tailscale": "tailscale",
		"tb":        "tb",
		"x":         "y",
	}
	if !maps.Equal(got, want) {
		t.Errorf("parseAskRepos = %v, want %v", got, want)
	}
}

func TestRestartArgv(t *testing.T) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.String("scope", "uncommitted", "")
	fs.String("focus", "", "")
	fs.String("agent", "", "")
	fs.String("client", "", "")
	fs.Bool("tui", false, "")
	if err := fs.Parse([]string{"-scope", "commit", "-agent", "block:a", "-client", "client:old", "dir"}); err != nil {
		t.Fatal(err)
	}
	got := restartArgv("/bin/wk", "diff", fs, map[string]string{
		"focus":   "a.go",
		"client":  "client:new",
		"tui":     "true",
		"unknown": "x",
	})
	want := []string{"/bin/wk", "diff", "-agent=block:a", "-client=client:new", "-focus=a.go", "-scope=commit", "-tui=true", "--", "dir"}
	if !slices.Equal(got, want) {
		t.Fatalf("restartArgv = %q, want %q", got, want)
	}
	// A second restart gives the same argv: it does not grow.
	fs2 := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs2.String("scope", "uncommitted", "")
	fs2.String("focus", "", "")
	fs2.String("agent", "", "")
	fs2.String("client", "", "")
	fs2.Bool("tui", false, "")
	if err := fs2.Parse(got[2:]); err != nil {
		t.Fatal(err)
	}
	if again := restartArgv("/bin/wk", "diff", fs2, nil); !slices.Equal(again, want) {
		t.Errorf("second restartArgv = %q, want %q", again, want)
	}
}
