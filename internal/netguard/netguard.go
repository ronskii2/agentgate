// Package netguard provides HTTP clients whose dialer refuses private, loopback,
// link-local and other non-public destinations (SPEC §5.1.5). It is used for every
// outbound request whose destination can be influenced by a client (Web Bot Auth key
// directories, platform webhooks, UCP profiles). The check runs on the resolved IP at
// connect time, so DNS rebinding cannot bypass it.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrBlocked is returned when a connection to a non-public address is attempted.
var ErrBlocked = errors.New("netguard: destination address is not public")

var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",          // "this" network
	"10.0.0.0/8",         // RFC 1918
	"100.64.0.0/10",      // CGNAT / Tailscale
	"127.0.0.0/8",        // loopback
	"169.254.0.0/16",     // link-local, cloud metadata
	"172.16.0.0/12",      // RFC 1918
	"192.0.0.0/24",       // IETF protocol assignments
	"192.0.2.0/24",       // TEST-NET-1
	"192.88.99.0/24",     // 6to4 relay
	"192.168.0.0/16",     // RFC 1918
	"198.18.0.0/15",      // benchmarking
	"198.51.100.0/24",    // TEST-NET-2
	"203.0.113.0/24",     // TEST-NET-3
	"224.0.0.0/4",        // multicast
	"240.0.0.0/4",        // reserved
	"255.255.255.255/32", // broadcast
	"::/128",             // unspecified
	"::1/128",            // loopback
	"::/96",              // deprecated IPv4-compatible IPv6
	"::ffff:0:0/96",      // IPv4-mapped (checked again after unmapping)
	"::ffff:0:0:0/96",    // IPv4-translated (RFC 2765)
	"64:ff9b::/96",       // NAT64
	"64:ff9b:1::/48",     // local-use NAT64
	"100::/64",           // discard
	"2001::/23",          // IETF protocol assignments
	"2001:db8::/32",      // documentation
	"2002::/16",          // 6to4
	"fc00::/7",           // unique local
	"fe80::/10",          // link-local
	"ff00::/8",           // multicast
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// IsPublic reports whether ip is a globally routable unicast address.
func IsPublic(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap().WithZone("")
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast()
}

// control is installed as net.Dialer.Control and runs after DNS resolution, right
// before connect(2), with the literal destination address.
func control(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrBlocked, address)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !IsPublic(ip) {
		return fmt.Errorf("%w: %s", ErrBlocked, address)
	}
	return nil
}

// Dialer returns a dialer that only connects to public addresses.
func Dialer() *net.Dialer {
	return &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, Control: control}
}

// Options tunes a guarded client.
type Options struct {
	Timeout      time.Duration
	MaxRedirects int
	// NoRedirects disables following HTTP redirects completely (overrides MaxRedirects).
	NoRedirects bool
	// AllowHTTP permits plain-http URLs. Off by default: client-influenced fetches
	// must use https.
	AllowHTTP bool
}

// Client returns an *http.Client that refuses non-public destinations, ignores
// environment proxies (a proxy would hide the real destination) and limits redirects.
func Client(o Options) *http.Client {
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Second
	}
	maxRedir := o.MaxRedirects
	if !o.NoRedirects && maxRedir == 0 {
		maxRedir = 3
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           Dialer().DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: o.Timeout,
	}
	return &http.Client{
		Transport: &schemeGuard{rt: tr, allowHTTP: o.AllowHTTP},
		Timeout:   o.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if o.NoRedirects || maxRedir < 0 {
				return fmt.Errorf("netguard: redirects are not allowed")
			}
			if len(via) >= maxRedir {
				return fmt.Errorf("netguard: too many redirects")
			}
			return nil
		},
	}
}

type schemeGuard struct {
	rt        http.RoundTripper
	allowHTTP bool
}

func (g *schemeGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" && !(g.allowHTTP && r.URL.Scheme == "http") {
		return nil, fmt.Errorf("netguard: scheme %q is not allowed", r.URL.Scheme)
	}
	return g.rt.RoundTrip(r)
}

// ResolvePublic resolves host and fails unless every address is public. It is a
// fast pre-check for config validation; the dialer check is the real enforcement.
func ResolvePublic(ctx context.Context, host string) error {
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if !IsPublic(a) {
			return fmt.Errorf("%w: %s resolves to %s", ErrBlocked, host, a)
		}
	}
	return nil
}
