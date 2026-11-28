package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserArgs(t *testing.T) {
	got := strings.Join(browserArgs("http://100.64.0.1:8080", "/d"), " ")
	for _, want := range []string{
		"--user-data-dir=/d",
		"--proxy-server=http://proxy.invalid:1",
		"--proxy-bypass-list=<-loopback>;100.64.0.1",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("browserArgs = %s, missing %s", got, want)
		}
	}
	if got := strings.Join(browserArgs("http://[fd7a::1]", "/d"), " "); !strings.Contains(got, ";[fd7a::1]") {
		t.Errorf("browserArgs for IPv6 = %s", got)
	}
}

// TestBrowserIsolation runs a real browser with browserArgs. A page from
// the sandbox tries to reach another host, here a server on another
// loopback address, in many ways. Nothing must arrive. Set
// AIX_TEST_CHROME to the path of a Chromium-based browser to run it.
func TestBrowserIsolation(t *testing.T) {
	chrome := os.Getenv("AIX_TEST_CHROME")
	if chrome == "" {
		t.Skip("set AIX_TEST_CHROME to a Chromium-based browser")
	}
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("no second loopback address: %v", err)
	}
	var hits atomic.Int32
	victim := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
		}),
	}
	go victim.Serve(ln)
	defer victim.Close()
	other := "http://" + ln.Addr().String()

	var mu sync.Mutex
	var results []string
	page := `<!doctype html><body><script>
function report(k,v){fetch('/result?'+k+'='+v)}
fetch('/self').then(()=>report('self','reached'),()=>report('self','blocked'));
fetch('OTHER/fetch',{mode:'no-cors'}).then(()=>report('fetch','reached'),()=>report('fetch','blocked'));
const ws=new WebSocket('OTHER/ws'.replace('http','ws'));ws.onopen=()=>report('ws','reached');ws.onerror=()=>report('ws','blocked');
const i=new Image();i.onload=i.onerror=()=>report('img','done');i.src='OTHER/img';
const f=document.createElement('form');f.method='POST';f.action='OTHER/form';f.target='x';
const fr=document.createElement('iframe');fr.name='x';document.body.append(fr,f);f.submit();
navigator.sendBeacon('OTHER/beacon','x');
</script>`
	sandbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, strings.ReplaceAll(page, "OTHER", other))
		case "/result":
			mu.Lock()
			results = append(results, r.URL.RawQuery)
			mu.Unlock()
		}
	}))
	defer sandbox.Close()

	browse := func(args []string) []string {
		t.Helper()
		mu.Lock()
		results = nil
		mu.Unlock()
		hits.Store(0)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		args = append(args, "--headless", "--no-sandbox", "--disable-gpu", sandbox.URL+"/")
		cmd := exec.CommandContext(ctx, chrome, args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer cmd.Wait()
		// Wait for the reports of the page, and a little more for the
		// requests that do not report.
		for range 300 {
			mu.Lock()
			n := len(results)
			mu.Unlock()
			if n >= 3 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(2 * time.Second)
		cancel()
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(results)
		return slices.Clone(results)
	}

	// Without the arguments, the page reaches the other host. This
	// shows that the test can see a request.
	got := browse([]string{"--user-data-dir=" + t.TempDir()})
	if hits.Load() == 0 {
		t.Fatalf("without isolation, nothing reached the other host; results %v", got)
	}

	got = browse(browserArgs(sandbox.URL, t.TempDir()))
	if n := hits.Load(); n != 0 {
		t.Errorf("with isolation, %d requests reached the other host; results %v", n, got)
	}
	if !slices.Contains(got, "self=reached") || !slices.Contains(got, "fetch=blocked") {
		t.Errorf("results = %v", got)
	}
}
