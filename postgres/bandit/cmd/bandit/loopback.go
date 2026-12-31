package main

import (
	"net"
	"net/http"
	"strings"
)

// loopbackOnly rejects requests whose Host is not localhost or a loopback IP.
// Binding to loopback does not stop DNS rebinding: a website the user visits
// can point its own domain at 127.0.0.1 and read the dashboard as same-origin.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil { // no port
			host = strings.TrimSuffix(strings.TrimPrefix(r.Host, "["), "]")
		}
		ip := net.ParseIP(host)
		if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "Host must be localhost or a loopback IP address", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
