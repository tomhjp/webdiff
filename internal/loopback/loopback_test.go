package loopback

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckAddr(t *testing.T) {
	for _, tc := range []struct {
		addr string
		ok   bool
	}{
		{"127.0.0.1:9419", true},
		{"[::1]:9419", true},
		{"0.0.0.0:9419", false},
		{":9419", false},
		{"localhost:9419", false},
		{"100.64.0.1:9419", false},
		{"127.0.0.1", false},
	} {
		if err := CheckAddr(tc.addr); (err == nil) != tc.ok {
			t.Errorf("CheckAddr(%q) = %v, want ok %v", tc.addr, err, tc.ok)
		}
	}
}

func TestHandler(t *testing.T) {
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		host string
		want int
	}{
		{"127.0.0.1:9419", http.StatusNoContent},
		{"127.0.0.1", http.StatusNoContent},
		{"[::1]:9419", http.StatusNoContent},
		{"localhost:9419", http.StatusNoContent},
		{"LOCALHOST", http.StatusNoContent},
		{"evil.example:9419", http.StatusForbidden},
		{"127.0.0.1.evil.example", http.StatusForbidden},
		{"100.64.0.1:9419", http.StatusForbidden},
		{"", http.StatusForbidden},
	} {
		r := httptest.NewRequest("POST", "/x", nil)
		r.Host = tc.host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("Host %q: %d, want %d", tc.host, w.Code, tc.want)
		}
	}
}
