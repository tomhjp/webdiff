package main

import (
	"maps"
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
