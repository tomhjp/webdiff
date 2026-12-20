package wkdiff

import "testing"

func TestWorkBranch(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string // "" for an error
	}{
		{"fix-thing", "tomhjp/fix-thing"},
		{"Fix2", "tomhjp/Fix2"},
		{"42", "tomhjp/42"},
		{"tomhjp/fix-thing", "tomhjp/fix-thing"},
		{"gabriel/queue-metrics", "gabriel/queue-metrics"},
		{"a/b/c", "a/b/c"},
		{"", ""},
		{"-x", ""},
		{"fix_thing", ""},
		{"fix thing", ""},
		{"fix.thing", ""},
		{"/x", ""},
		{"x/", ""},
		{"a//b", ""},
		{"-x/y", ""},
		{"a/b.lock", ""},
		{"a/b..c", ""},
	} {
		got, err := WorkBranch(tc.name, "tomhjp/")
		if tc.want == "" {
			if err == nil {
				t.Errorf("WorkBranch(%q) = %q, want an error", tc.name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("WorkBranch(%q) = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}
