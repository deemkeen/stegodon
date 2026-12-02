package web

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParseTrustedProxies(t *testing.T) {
	if got := ParseTrustedProxies(""); !reflect.DeepEqual(got, defaultTrustedProxies) {
		t.Errorf("empty setting: got %v", got)
	}
	if got := ParseTrustedProxies(" none "); got != nil {
		t.Errorf("none: got %v", got)
	}
	want := []string{"203.0.113.7", "10.0.0.0/8"}
	if got := ParseTrustedProxies("203.0.113.7, 10.0.0.0/8,"); !reflect.DeepEqual(got, want) {
		t.Errorf("list: got %v, want %v", got, want)
	}
}

func clientIPFor(t *testing.T, setting, remoteAddr, xff string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	g := gin.New()
	if err := g.SetTrustedProxies(ParseTrustedProxies(setting)); err != nil {
		t.Fatal(err)
	}
	var ip string
	g.GET("/", func(c *gin.Context) { ip = c.ClientIP() })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	g.ServeHTTP(httptest.NewRecorder(), req)
	return ip
}

func TestClientIP_TrustedProxies(t *testing.T) {
	// Public client spoofing X-Forwarded-For must not change its IP (rate-limit bypass)
	if ip := clientIPFor(t, "", "198.51.100.20:5555", "1.2.3.4"); ip != "198.51.100.20" {
		t.Errorf("spoofed header from public peer accepted: %s", ip)
	}
	// Reverse proxy on localhost forwards the real client IP
	if ip := clientIPFor(t, "", "127.0.0.1:5555", "1.2.3.4"); ip != "1.2.3.4" {
		t.Errorf("header from local proxy ignored: %s", ip)
	}
	// Proxy in a Docker network
	if ip := clientIPFor(t, "", "172.18.0.5:5555", "1.2.3.4"); ip != "1.2.3.4" {
		t.Errorf("header from private proxy ignored: %s", ip)
	}
	// "none": headers are never trusted
	if ip := clientIPFor(t, "none", "127.0.0.1:5555", "1.2.3.4"); ip != "127.0.0.1" {
		t.Errorf("header trusted with proxies disabled: %s", ip)
	}
	// Explicit public proxy
	if ip := clientIPFor(t, "203.0.113.7", "203.0.113.7:443", "1.2.3.4"); ip != "1.2.3.4" {
		t.Errorf("header from configured proxy ignored: %s", ip)
	}
}
