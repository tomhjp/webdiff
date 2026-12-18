package main

import (
	"slices"
	"testing"
)

func TestStreamDelta(t *testing.T) {
	cases := []struct {
		name       string
		old, new   []string
		drop, keep int
		append     []string
	}{
		{"unchanged", []string{"a", "b"}, []string{"a", "b"}, 0, 2, nil},
		{"append", []string{"a", "b"}, []string{"a", "b", "c"}, 0, 2, []string{"c"}},
		{"history shift", []string{"a", "b", "c"}, []string{"b", "c", "d"}, 1, 2, []string{"d"}},
		{"pi live tail redraw", []string{"a", "answer", "working", "footer"}, []string{"a", "answer", "more", "working", "footer"}, 0, 2, []string{"more", "working", "footer"}},
		{"shift and tail redraw", []string{"old", "a", "b", "status"}, []string{"a", "b", "new", "status"}, 1, 2, []string{"new", "status"}},
		{"full redraw", []string{"a", "b", "c"}, []string{"x", "y"}, 3, 0, []string{"x", "y"}},
		{"single blank is not an anchor", []string{"a", "", "b"}, []string{"", "x"}, 3, 0, []string{"", "x"}},
		{"empty old", nil, []string{"a"}, 0, 0, []string{"a"}},
		{"empty new", []string{"a", "b"}, nil, 2, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drop, keep, appendLines := streamDelta(tc.old, tc.new)
			if drop != tc.drop || keep != tc.keep || !slices.Equal(appendLines, tc.append) {
				t.Fatalf("streamDelta(%v, %v) = (%d, %d, %v), want (%d, %d, %v)", tc.old, tc.new, drop, keep, appendLines, tc.drop, tc.keep, tc.append)
			}
			got := append(slices.Clone(tc.old[drop:drop+keep]), appendLines...)
			if !slices.Equal(got, tc.new) {
				t.Fatalf("patch reconstructs %v, want %v", got, tc.new)
			}
		})
	}
}

func TestSortSessionPanes(t *testing.T) {
	panes := []SessionPane{
		{
			Session:  "z-old",
			Index:    "0.0",
			LastUsed: 100,
		},
		{
			Session:  "b-new",
			Index:    "1.0",
			LastUsed: 300,
		},
		{
			Session:  "a-new",
			Index:    "1.1",
			LastUsed: 300,
		},
		{
			Session:  "a-new",
			Index:    "0.0",
			LastUsed: 300,
		},
	}

	sortSessionPanes(panes)

	got := make([]string, 0, len(panes))
	for _, pane := range panes {
		got = append(got, pane.Session+":"+pane.Index)
	}
	want := []string{"a-new:0.0", "a-new:1.1", "b-new:1.0", "z-old:0.0"}
	if !slices.Equal(got, want) {
		t.Fatalf("sorted panes = %v, want %v", got, want)
	}
}

// resolveAgent is the allowlist for `?agent=`, whose value reaches
// `bash -lc` — anything not in knownAgents must come back as the
// configured default rather than as itself.
func TestResolveAgent(t *testing.T) {
	agentName, agentCmd = "claude", "claude"

	cases := []struct {
		id       string
		wantName string
		wantCmd  string
	}{
		{"pi", "pi", "pi"},
		{"claude", "claude", "claude"},
		{"", "claude", "claude"},
		{"bogus", "claude", "claude"},
		{"rm -rf /", "claude", "claude"},
		{"PI", "claude", "claude"},
	}
	for _, tc := range cases {
		name, cmd := resolveAgent(tc.id)
		if name != tc.wantName || cmd != tc.wantCmd {
			t.Errorf("resolveAgent(%q) = (%q, %q), want (%q, %q)", tc.id, name, cmd, tc.wantName, tc.wantCmd)
		}
	}
}

// An operator-configured agent outside knownAgents still has to be
// offered, or the drop-down couldn't express "leave it as it is".
func TestAgentChoicesIncludesConfiguredDefault(t *testing.T) {
	agentName, agentCmd = "opencode", "opencode --foo"
	got := agentChoices()
	want := []string{"claude", "opencode", "pi"}
	if !slices.Equal(got, want) {
		t.Errorf("agentChoices() = %v, want %v", got, want)
	}

	agentName, agentCmd = "claude", "claude"
	got = agentChoices()
	want = []string{"claude", "pi"}
	if !slices.Equal(got, want) {
		t.Errorf("agentChoices() = %v, want %v", got, want)
	}
}
