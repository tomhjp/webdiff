package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	tests := []struct {
		name string
		e    env
		want mode
	}{
		{"vscode terminal", env{goos: "linux", inVSCode: true, hasReal: true, rexBlock: "block:x"}, modeReal},
		{"mac, no rex", env{goos: "darwin", hasReal: true}, modeReal},
		{"ssh, no rex", env{goos: "linux", hasReal: true, sshSession: true}, modePlain},
		{"linux, no code, no rex", env{goos: "linux"}, modePlain},
		{"rex on mac, mac app", env{goos: "darwin", hasReal: true, rexBlock: "b", clientPlatform: "macos"}, modeReal},
		{"rex on mac, iphone", env{goos: "darwin", hasReal: true, rexBlock: "b", clientPlatform: "ios"}, modeRexBlocks},
		{"sandbox, mac app", env{goos: "linux", rexBlock: "b", clientPlatform: "macos"}, modeMac},
		{"sandbox, iphone", env{goos: "linux", rexBlock: "b", clientPlatform: "ios"}, modeRexBlocks},
		{"sandbox, no owner", env{goos: "linux", rexBlock: "b"}, modeMac},
		{"linux desktop, linux app", env{goos: "linux", gui: true, hasReal: true, rexBlock: "b", clientPlatform: "linux"}, modeReal},
		{"linux with code, mac app", env{goos: "linux", hasReal: true, rexBlock: "b", clientPlatform: "macos"}, modeMac},
	}
	for _, tt := range tests {
		if got := decide(tt.e); got != tt.want {
			t.Errorf("%s: decide = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestClientPlatform(t *testing.T) {
	// From "rex client ls --json", Rex 1.1.0-snapshot.3731.
	out := []byte(`{"clients":[
{"client_id":"client:01a2a343-874a-7523-af9a-453157978a55","info":{"kind":"other","name":"webdiff"},"label":null},
{"client_id":"client:01a2a419-92fa-7779-b660-d40b8baeb87b","info":{"kind":"app","platform":"ios","name":"Rex","version":"1.0.4-preview.2488","label":"iPhone"},"label":null},
{"client_id":"client:01a2a429-6943-79c3-b0ee-6bcf25702ba4","info":{"kind":"app","platform":"macos","name":"Rex","version":"1.0.2-snapshot.2511","label":"Tailscale MacBook Pro"},"label":null}]}`)
	for id, want := range map[string]string{
		"client:01a2a429-6943-79c3-b0ee-6bcf25702ba4": "macos",
		"client:01a2a419-92fa-7779-b660-d40b8baeb87b": "ios",
		"client:01a2a343-874a-7523-af9a-453157978a55": "",
		"client:none": "",
	} {
		if got, err := clientPlatform(out, id); err != nil || got != want {
			t.Errorf("clientPlatform(%s) = %q, %v; want %q", id, got, err, want)
		}
	}
}

func TestParseCodeArgs(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	got, err := parseCodeArgs([]string{"-g", "a.go:12", "b"})
	if err != nil {
		t.Fatal(err)
	}
	want := []target{{Path: filepath.Join(dir, "a.go"), Line: 12}, {Path: filepath.Join(dir, "b")}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("parseCodeArgs = %+v, want %+v", got, want)
	}
	if got, _ := parseCodeArgs(nil); len(got) != 1 || got[0].Path != dir {
		t.Errorf("parseCodeArgs(nil) = %+v, want %s", got, dir)
	}
	// Without -g, a colon is part of the name.
	if got, _ := parseCodeArgs([]string{"x:3"}); got[0].Line != 0 {
		t.Errorf("x:3 without -g: line %d", got[0].Line)
	}
	for _, bad := range [][]string{{"--wait", "a"}, {"--diff", "a", "b"}} {
		if _, err := parseCodeArgs(bad); err == nil {
			t.Errorf("parseCodeArgs(%q): no error", bad)
		}
	}
}

func TestVSCodeURL(t *testing.T) {
	tests := []struct {
		h    sshTarget
		t    target
		want string
	}{
		{sshTarget{host: "sandbox"}, target{Path: "/home/u/ai/webdiff"}, "vscode://vscode-remote/ssh-remote+sandbox/home/u/ai/webdiff"},
		{sshTarget{user: "u", host: "box.ts.net"}, target{Path: "/a/b.go", Line: 7}, "vscode://vscode-remote/ssh-remote+u@box.ts.net/a/b.go:7"},
	}
	for _, tt := range tests {
		got, err := vscodeURL(tt.h, tt.t)
		if err != nil || got != tt.want {
			t.Errorf("vscodeURL(%v, %v) = %q, %v; want %q", tt.h, tt.t, got, err, tt.want)
		}
	}
	// A port gives the hex JSON form of Remote-SSH.
	got, err := vscodeURL(sshTarget{host: "h", port: 2222}, target{Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	auth := strings.TrimSuffix(strings.TrimPrefix(got, "vscode://vscode-remote/ssh-remote+"), "/x")
	b, err := hex.DecodeString(auth)
	if err != nil {
		t.Fatalf("authority %q: %v", auth, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["hostName"] != "h" || m["port"] != float64(2222) {
		t.Errorf("authority JSON = %s", b)
	}
	for _, bad := range []target{{Path: "rel"}, {Path: "/a/../b"}, {Path: "/a b"}, {Path: "/a\x1b[31m"}, {Path: "/a?x"}, {Path: "/a#x"}} {
		if _, err := vscodeURL(sshTarget{host: "h"}, bad); err == nil {
			t.Errorf("vscodeURL(%q): no error", bad.Path)
		}
	}
	if _, err := vscodeURL(sshTarget{host: "-oProxyCommand=x"}, target{Path: "/a"}); err == nil {
		t.Error("bad host: no error")
	}
}

func TestEndpointSSH(t *testing.T) {
	tests := []struct {
		ep   string
		want sshTarget
		ok   bool
	}{
		{"ssh://tproctor-llm-sandbox", sshTarget{host: "tproctor-llm-sandbox"}, true},
		{"ssh://ubuntu@box:2222", sshTarget{user: "ubuntu", host: "box", port: 2222}, true},
		{"ssh://box:22", sshTarget{host: "box"}, true},
		{"studio.tail1234.ts.net", sshTarget{host: "studio.tail1234.ts.net"}, true},
		{"tailnet://studio.tail1234.ts.net.:7297", sshTarget{host: "studio.tail1234.ts.net"}, true},
		{"unix:///tmp/rex.sock", sshTarget{}, false},
		{"ssh://-oProxyCommand=x", sshTarget{}, false},
	}
	for _, tt := range tests {
		got, ok := endpointSSH(tt.ep)
		if ok != tt.ok || got != tt.want {
			t.Errorf("endpointSSH(%q) = %+v, %v; want %+v, %v", tt.ep, got, ok, tt.want, tt.ok)
		}
	}
}

func TestTargetsFrom(t *testing.T) {
	now := time.Now().Unix()
	good, _ := json.Marshal(request{Targets: []target{{Path: "/a/b", Line: 3}}, Time: now})
	got, err := targetsFrom(string(good), "/ignored")
	if err != nil || len(got) != 1 || got[0].Path != "/a/b" || got[0].Line != 3 {
		t.Errorf("targetsFrom(good) = %+v, %v", got, err)
	}
	got, err = targetsFrom("{}", "file://host/home/u/x")
	if err != nil || got[0].Path != "/home/u/x" {
		t.Errorf("targetsFrom({}, file URL) = %+v, %v", got, err)
	}
	old, _ := json.Marshal(request{Targets: []target{{Path: "/a"}}, Time: now - 3600})
	bad := []string{
		string(old),
		`{"targets":[{"path":"/a/../etc"}],"time":` + itoa(now) + `}`,
		`{"targets":[{"path":"/a"}],"time":` + itoa(now) + `,"cmd":"x"}`,
		`{"targets":[],"time":` + itoa(now) + `}`,
		`not json`,
	}
	for _, b := range bad {
		if _, err := targetsFrom(b, "/x"); err == nil {
			t.Errorf("targetsFrom(%q): no error", b)
		}
	}
	if _, err := targetsFrom("", "/a b"); err == nil {
		t.Error("bad cwd: no error")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestPendingRoundTrip(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	block := "block:01a2a383-f7de-7a6b-9711-0ad31679cbd6"
	ts := []target{{Path: "/home/u/ai/webdiff"}}
	if err := requestMac(block, ts); err != nil {
		t.Fatal(err)
	}
	f, _ := pendingFile(block)
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := targetsFrom(string(b), "")
	if err != nil || got[0] != ts[0] {
		t.Errorf("targetsFrom(pending) = %+v, %v", got, err)
	}
	if _, err := pendingFile("block:../../etc/passwd"); err == nil {
		t.Error("pendingFile: bad block accepted")
	}
}

func TestHostFromFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "hosts")
	os.WriteFile(f, []byte("# label sshhost\nSandbox  ubuntu@llm-sandbox\nother x\n"), 0o600)
	h, ok, err := hostFromFile(f, "sandbox")
	if err != nil || !ok || h != (sshTarget{user: "ubuntu", host: "llm-sandbox"}) {
		t.Errorf("hostFromFile = %+v, %v, %v", h, ok, err)
	}
	if _, ok, _ := hostFromFile(f, "none"); ok {
		t.Error("hostFromFile(none): found")
	}
}

func TestLuaQuote(t *testing.T) {
	if got := luaQuote(`/Users/a "b"\c`); got != `"/Users/a \"b\"\\c"` {
		t.Errorf("luaQuote = %s", got)
	}
}

// eventLine makes a line of "rex events --all --json" with a program
// status record, as Rex 1.1.0-snapshot.3731 sends it.
func eventLine(id, state, kind, app, msg string) []byte {
	rec := map[string]any{
		"id":            id,
		"state":         state,
		"kind":          kind,
		"app":           app,
		"effective_app": app,
		"msg":           msg,
		"owner":         map[string]any{"pid": 1, "name": "bash"},
	}
	ev := map[string]any{
		"type": "session_event",
		"payload": map[string]any{
			"session_id": "session:01a2a446-f61e-7d43-9839-7922995edbad",
			"event": map[string]any{
				"type": "block_event",
				"payload": map[string]any{
					"block_id":     "block:01a2a446-f635-74a0-bdeb-e07c05731bec",
					"creator_name": "com.superlogical.terminal",
					"name":         "program_status_changed",
					"payload":      map[string]any{"id": id, "record": rec, "reason": "report"},
				},
			},
		},
	}
	b, _ := json.Marshal(ev)
	return b
}

func TestParseOpenEvent(t *testing.T) {
	// A line copied from rex events --all --json.
	real := []byte(`{"type":"session_event","payload":{"session_id":"session:01a2a446-f61e-7d43-9839-7922995edbad","event":{"type":"block_event","payload":{"block_id":"block:01a2a446-f635-74a0-bdeb-e07c05731bec","creator_name":"com.superlogical.terminal","name":"program_status_changed","payload":{"id":"rcode/abc123","record":{"id":"rcode/abc123","state":"blocked","kind":"permission","app":"rcode","effective_app":"rcode","msg":"Open in VS Code: /home/ubuntu/ai/webdiff:12 /tmp/x","owner":{"pid":381125,"name":"bash"}},"reason":"report"}}}}}`)
	got, ok := parseOpenEvent(real)
	want := []target{{Path: "/home/ubuntu/ai/webdiff", Line: 12}, {Path: "/tmp/x"}}
	if !ok || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("parseOpenEvent(real) = %+v, %v", got, ok)
	}
	bad := [][]byte{
		eventLine("rcode/1", "working", "permission", "rcode", "Open in VS Code: /a"),
		eventLine("rcode/1", "blocked", "auth", "rcode", "Open in VS Code: /a"),
		eventLine("rcode/1", "blocked", "permission", "other", "Open in VS Code: /a"),
		eventLine("x/1", "blocked", "permission", "rcode", "Open in VS Code: /a"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open: /a"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open in VS Code: /a;rm -rf ~"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open in VS Code: /a/../b"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open in VS Code: rel"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open in VS Code: /a:x"),
		eventLine("rcode/1", "blocked", "permission", "rcode", "Open in VS Code: "+strings.Repeat("/a ", 11)),
		[]byte(`{"type":"session_created"}`),
		[]byte(`not json`),
	}
	for _, b := range bad {
		if ts, ok := parseOpenEvent(b); ok {
			t.Errorf("parseOpenEvent(%s) = %+v, want no", b, ts)
		}
	}
}

func TestStatusReportRoundTrip(t *testing.T) {
	ts := []target{{Path: "/home/u/ai/webdiff/main.go", Line: 42}, {Path: "/home/u/docs"}}
	seq, err := statusReport(ts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(seq, "\x1b]7501;state=blocked:kind=permission:app=rcode:id=rcode/") || !strings.HasSuffix(seq, "\x1b\\") {
		t.Fatalf("statusReport = %q", seq)
	}
	// Decode msg as Rex does, then parse the event as rcode watch does.
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]7501;"), "\x1b\\")
	kv := map[string]string{}
	for _, p := range strings.Split(body, ":") {
		k, v, _ := strings.Cut(p, "=")
		kv[k] = v
	}
	msg, err := base64.StdEncoding.DecodeString(kv["msg"])
	if err != nil {
		t.Fatal(err)
	}
	got, ok := parseOpenEvent(eventLine(kv["id"], kv["state"], kv["kind"], kv["app"], string(msg)))
	if !ok || len(got) != 2 || got[0] != ts[0] || got[1] != ts[1] {
		t.Errorf("round trip = %+v, %v", got, ok)
	}
	long := []target{{Path: "/" + strings.Repeat("a", 2100)}}
	if _, err := statusReport(long); err == nil {
		t.Error("statusReport(long): no error")
	}
}
