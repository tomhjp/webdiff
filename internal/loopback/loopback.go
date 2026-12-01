// Package loopback has the checks of the development listeners of the
// sandbox service and of wdd. These listeners are on a loopback address
// and have no identity check.
//
// A loopback address alone does not stop a web page: a page in a
// browser on the same host can make a name of its own resolve to
// 127.0.0.1 (DNS rebinding), and then call the listener as the same
// origin. Such a request has the name of the page in its Host header.
// Thus Handler accepts only a Host that is a loopback IP address or
// "localhost".
package loopback

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
)

// CheckAddr returns an error if addr is not a loopback IP address and a
// port.
func CheckAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s is not a loopback address", addr)
	}
	return nil
}

// Handler returns h with a check of the Host header of each request.
func Handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			log.Printf("loopback listener: denied %s %s with Host %q", r.Method, r.URL.Path, r.Host)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// isLoopbackHost reports whether hostport, the Host of a request, names
// a loopback address: a loopback IP address or "localhost", with or
// without a port.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
