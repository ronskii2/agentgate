// Package upstream is the HTTP client AgentGate uses for its own requests to a
// site's origin (sitemap and page fetches, WooCommerce APIs, OpenAPI operations).
//
// Every request is tagged with "Via: 1.1 agentgate" and an X-AgentGate-Hop counter,
// and in sidecar mode with the internal bypass token, so that a misconfigured web
// server cannot route AgentGate's own traffic back into AgentGate forever (SPEC §3.2).
package upstream

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Header names used for loop prevention (SPEC §3.2).
const (
	HeaderHop    = "X-AgentGate-Hop"
	HeaderBypass = "X-AgentGate-Internal-Bypass"
	ViaValue     = "1.1 agentgate"
	// MaxHop is the incoming hop count at which a request is refused with 508.
	MaxHop = 2
)

// Client sends requests to one site's origin.
type Client struct {
	// Base is the origin base URL (scheme://host:port), without a path.
	Base *url.URL
	// Host is the Host header to send (the site's primary domain).
	Host string
	// BypassToken, when set, is sent as X-AgentGate-Internal-Bypass.
	BypassToken string
	HTTP        *http.Client
	UserAgent   string
}

// New creates a client. base is the upstream URL or, for php_fastcgi sites, the
// internal loopback listener.
func New(base, host, bypassToken string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("upstream: invalid base URL %q", base)
	}
	u.Path, u.RawQuery = "", ""
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
	}
	return &Client{
		Base:        u,
		Host:        host,
		BypassToken: bypassToken,
		HTTP:        &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: sameOrigin},
		UserAgent:   "AgentGate/1 (+https://github.com/ronskii2/agentgate)",
	}, nil
}

func sameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("upstream: too many redirects")
	}
	if req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

// Tag adds the loop-prevention headers to an outgoing request. hop is the hop
// counter value to send (incoming value + 1, or 1 for requests AgentGate originates).
func Tag(h http.Header, hop int, bypassToken string) {
	if v := h.Get("Via"); v != "" {
		h.Set("Via", v+", "+ViaValue)
	} else {
		h.Set("Via", ViaValue)
	}
	h.Set(HeaderHop, fmt.Sprint(hop))
	if bypassToken != "" {
		h.Set(HeaderBypass, bypassToken)
	}
}

// NewRequest builds a request for path (which may contain a query) on the origin.
func (c *Client) NewRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	u := c.Base.ResolveReference(ref)
	u.Scheme, u.Host = c.Base.Scheme, c.Base.Host
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if c.Host != "" {
		req.Host = c.Host
	}
	req.Header.Set("User-Agent", c.UserAgent)
	Tag(req.Header, 1, c.BypassToken)
	return req, nil
}

// Do sends a request built with NewRequest.
func (c *Client) Do(req *http.Request) (*http.Response, error) { return c.HTTP.Do(req) }

// Get fetches path.
func (c *Client) Get(ctx context.Context, path string, hdr http.Header) (*http.Response, error) {
	req, err := c.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	return c.Do(req)
}

// ReadBypassToken reads the internal bypass token file; a missing file yields "".
func ReadBypassToken(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
