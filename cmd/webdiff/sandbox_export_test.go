package main

import (
	"strings"
	"testing"
)

// Two repos get two export repos, also when their readable names are
// the same.
func TestExportName(t *testing.T) {
	names := map[string]string{}
	for _, dir := range []string{
		"/home/u/ai/foo/.git",
		"/home/u/src/foo/.git",
		"/home/u/repos/a.git",
		"/home/u/repos/b.git",
		"/home/u/repos/.git",
		"/home/u/ai/has space/.git",
		"/home/u/ai/.hidden/.git",
	} {
		name := exportName(dir)
		if !exportNameRE.MatchString(name) {
			t.Errorf("exportName(%q) = %q, which is not a valid name", dir, name)
		}
		if other, ok := names[name]; ok {
			t.Errorf("%q and %q have the same name %q", dir, other, name)
		}
		names[name] = dir
		if exportName(dir+"/") != name {
			t.Errorf("exportName(%q) changes with a final slash", dir)
		}
	}
	for dir, prefix := range map[string]string{
		"/home/u/ai/foo/.git": "foo-",
		"/home/u/repos/a.git": "a-",
	} {
		if name := exportName(dir); !strings.HasPrefix(name, prefix) {
			t.Errorf("exportName(%q) = %q, want the prefix %q", dir, name, prefix)
		}
	}
}
