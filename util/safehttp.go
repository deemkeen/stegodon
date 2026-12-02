package util

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"
)

// Outbound requests to remote servers (actor/object fetches, WebFinger, avatars,
// deliveries) use URLs that other servers control. Without a guard, a remote actor
// could point its inbox, avatar or key at 127.0.0.1, the cloud metadata endpoint or
// a host on the LAN and let stegodon make requests on its behalf (SSRF).
//
// The guard runs in the dialer, after DNS resolution, so it also covers redirects
// and DNS rebinding: every connection is checked against the address it really
// connects to.

// ErrForbiddenAddress is returned when an outbound connection targets a non-public address.
var ErrForbiddenAddress = errors.New("connection to non-public address blocked")

var allowPrivateNetworks atomic.Bool

// SetAllowPrivateNetworks disables the SSRF guard. Only meant for local development,
// e.g. federating between instances on the same LAN without a tunnel.
func SetAllowPrivateNetworks(allow bool) {
	allowPrivateNetworks.Store(allow)
}

// Special-purpose ranges that are not covered by netip.Addr's Is* helpers.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, incl. broadcast
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

// IsPublicAddress reports whether ip is a globally routable unicast address.
func IsPublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	// NAT64 (64:ff9b::/96) embeds an IPv4 address: judge the embedded one
	if nat64 := netip.MustParsePrefix("64:ff9b::/96"); nat64.Contains(ip) {
		b := ip.As16()
		return IsPublicAddress(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	}
	return true
}

// checkDialAddress is used as net.Dialer.Control: address is the resolved IP:port.
func checkDialAddress(network, address string, _ syscall.RawConn) error {
	if allowPrivateNetworks.Load() {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, address)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !IsPublicAddress(ip) {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, host)
	}
	return nil
}

const maxRedirects = 5

// safeTransport is shared by all guarded clients so connections are pooled.
var safeTransport = &http.Transport{
	Proxy: nil, // proxies would bypass the address check
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   checkDialAddress,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   10,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
		return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
	}
	return nil
}

// NewSafeHTTPClient returns an HTTP client for requests to remote fediverse servers.
// It refuses connections to loopback, private, link-local and other non-public
// addresses (also after redirects), only follows http(s) redirects and ignores
// proxy environment variables, which would bypass the address check.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     safeTransport,
		CheckRedirect: checkRedirect,
	}
}

var sharedSafeClient = NewSafeHTTPClient(10 * time.Second)

// SafeHTTPClient returns a shared guarded client with a 10 second timeout.
// Per-request deadlines can be set with a context.
func SafeHTTPClient() *http.Client {
	return sharedSafeClient
}
