package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoopbackOnly(t *testing.T) {
	h := loopbackOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for host, want := range map[string]int{
		"127.0.0.1:8080":                200,
		"127.0.0.1":                     200,
		"localhost:8080":                200,
		"LOCALHOST":                     200,
		"[::1]:8080":                    200,
		"[::1]":                         200,
		"":                              403,
		"attacker.example:8080":         403,
		"localhost.attacker.example":    403,
		"127.0.0.1.attacker.example:80": 403,
		"192.168.1.5:8080":              403,
		"0.0.0.0:8080":                  403,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, w.Code, want)
		}
	}
}
