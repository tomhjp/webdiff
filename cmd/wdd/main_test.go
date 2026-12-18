package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPSRedirect(t *testing.T) {
	for _, tc := range []struct {
		host, target, want string
	}{
		{"wdd.example.ts.net", "http://100.64.0.1/worktrees/a-b/?n=2", "https://wdd.example.ts.net/worktrees/a-b/?n=2"},
		{"wdd.example.ts.net:8443", "http://wdd.example.ts.net/", "https://wdd.example.ts.net:8443/"},
		// The Host of the request does not select the target.
		{"wdd.example.ts.net", "http://evil.example/x", "https://wdd.example.ts.net/x"},
	} {
		w := httptest.NewRecorder()
		httpsRedirect(tc.host).ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want {
			t.Errorf("%s: %d %q, want %q", tc.target, w.Code, w.Header().Get("Location"), tc.want)
		}
	}
}
