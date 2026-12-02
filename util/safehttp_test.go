package util

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"
)

func TestIsPublicAddress(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":          true,
		"1.1.1.1":          true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"::1":              false,
		"10.1.2.3":         false,
		"172.16.0.1":       false,
		"192.168.1.1":      false,
		"169.254.169.254":  false, // cloud metadata
		"100.64.0.1":       false, // CGNAT
		"0.0.0.0":          false,
		"::":               false,
		"fe80::1":          false,
		"fd00::1":          false,
		"224.0.0.1":        false,
		"255.255.255.255":  false,
		"::ffff:127.0.0.1": false, // IPv4-mapped loopback
		"64:ff9b::a00:1":   false, // NAT64 of 10.0.0.1
		"64:ff9b::808:808": true,  // NAT64 of 8.8.8.8
	}
	for in, want := range cases {
		if got := IsPublicAddress(netip.MustParseAddr(in)); got != want {
			t.Errorf("IsPublicAddress(%s) = %v, want %v", in, got, want)
		}
	}
}

func TestSafeHTTPClient_BlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	_, err := NewSafeHTTPClient(2 * time.Second).Get(srv.URL)
	if err == nil {
		t.Fatal("expected request to loopback test server to be blocked")
	}
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("expected ErrForbiddenAddress, got %v", err)
	}
}

func TestSafeHTTPClient_BlocksMetadataHostname(t *testing.T) {
	// "localhost" resolves to a loopback address; the check runs after resolution
	_, err := NewSafeHTTPClient(2 * time.Second).Get("http://localhost:1/")
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("expected ErrForbiddenAddress for localhost, got %v", err)
	}
}

func TestSafeHTTPClient_AllowPrivateNetworks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()

	SetAllowPrivateNetworks(true)
	defer SetAllowPrivateNetworks(false)

	resp, err := NewSafeHTTPClient(2 * time.Second).Get(srv.URL)
	if err != nil {
		t.Fatalf("expected request to succeed with private networks allowed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}
}

func TestSafeHTTPClient_RedirectToLoopbackBlocked(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	// Let the first hop through, then block: simulates a public server that
	// redirects to an internal address.
	SetAllowPrivateNetworks(true)
	client := NewSafeHTTPClient(2 * time.Second)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		SetAllowPrivateNetworks(false)
		return checkRedirect(req, via)
	}
	defer SetAllowPrivateNetworks(false)

	_, err := client.Get(redirector.URL)
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("expected redirect target to be blocked, got %v", err)
	}
}

func TestCheckRedirect_RejectsOtherSchemes(t *testing.T) {
	req := &http.Request{URL: &url.URL{Scheme: "file", Path: "/etc/passwd"}}
	if err := checkRedirect(req, nil); err == nil {
		t.Fatal("expected file:// redirect to be rejected")
	}
	via := make([]*http.Request, maxRedirects)
	req = &http.Request{URL: &url.URL{Scheme: "https", Host: "example.com"}}
	if err := checkRedirect(req, via); err == nil {
		t.Fatal("expected redirect limit to be enforced")
	}
}
