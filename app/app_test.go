package app

import (
	"net/http"
	"testing"
)

func TestNewHTTPServerHasTimeouts(t *testing.T) {
	srv := newHTTPServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("all HTTP server timeouts must be set: %+v", srv)
	}
	if srv.MaxHeaderBytes <= 0 || srv.MaxHeaderBytes > 1<<20 {
		t.Fatalf("unexpected MaxHeaderBytes %d", srv.MaxHeaderBytes)
	}
}

func TestListenAddr(t *testing.T) {
	cases := map[string]string{
		listenAddr("127.0.0.1", 9999): "127.0.0.1:9999",
		listenAddr("0.0.0.0", 9999):   "0.0.0.0:9999",
		listenAddr("", 9999):          ":9999",
		listenAddr("::1", 9999):       "[::1]:9999",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("listenAddr = %q, want %q", got, want)
		}
	}
}
