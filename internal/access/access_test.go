package access

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

type fakeDNS struct {
	ptr  map[string][]string
	host map[string][]string
}

func (f fakeDNS) LookupAddr(_ context.Context, a string) ([]string, error) {
	if v, ok := f.ptr[a]; ok {
		return v, nil
	}
	return nil, errors.New("nxdomain")
}
func (f fakeDNS) LookupHost(_ context.Context, h string) ([]string, error) {
	if v, ok := f.host[h]; ok {
		return v, nil
	}
	return nil, errors.New("nxdomain")
}

func TestFCrDNS(t *testing.T) {
	dns := fakeDNS{
		ptr: map[string][]string{
			"66.249.66.1": {"crawl-66-249-66-1.googlebot.com."},
			"6.6.6.6":     {"crawl.googlebot.com.evil.example."},
			"7.7.7.7":     {"crawl-7.googlebot.com."}, // forward lookup points elsewhere
			"34.1.2.3":    {"3.2.1.34.bc.googleusercontent.com."},
		},
		host: map[string][]string{
			"crawl-66-249-66-1.googlebot.com":   {"66.249.66.1"},
			"crawl-7.googlebot.com":             {"8.8.8.8"},
			"3.2.1.34.bc.googleusercontent.com": {"34.1.2.3"},
		},
	}
	id := NewIdentifier(Options{VerifySearchRDNS: true, Resolver: dns})
	ua := "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
	for ip, want := range map[string]Tier{"66.249.66.1": TierSearchVerified, "6.6.6.6": TierSearchSpoofed, "7.7.7.7": TierSearchSpoofed, "34.1.2.3": TierSearchSpoofed, "1.2.3.4": TierSearchSpoofed} {
		got := id.Identify(context.Background(), ua, netip.MustParseAddr(ip))
		if got.Tier != want || got.Class != ClassSearch {
			t.Errorf("%s: got %+v want tier %s", ip, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	id := NewIdentifier(Options{})
	for ua, want := range map[string]Class{
		"TelegramBot (like TwitterBot)": ClassPreview,
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0; +claudebot@anthropic.com)": ClassAI,
		"curl/8.5.0":                           ClassTool,
		"Mozilla/5.0 (Macintosh) Chrome/150.0": ClassHuman,
	} {
		if got := id.Identify(context.Background(), ua, netip.MustParseAddr("1.2.3.4")).Class; got != want {
			t.Errorf("%q: %s want %s", ua, got, want)
		}
	}
}

func TestSubnetLimiter(t *testing.T) {
	l := NewSubnetLimiter(3)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	a, b := netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.200")
	for i := 0; i < 3; i++ {
		if !l.Allow(a) {
			t.Fatal("within burst")
		}
	}
	if l.Allow(b) {
		t.Fatal("same /24 must share the bucket")
	}
	if !l.Allow(netip.MustParseAddr("10.0.1.1")) {
		t.Fatal("other subnet has its own bucket")
	}
	now = now.Add(20 * time.Second)
	if !l.Allow(a) {
		t.Fatal("refilled after 20s at 3/min")
	}
}

func TestPublicWebResource(t *testing.T) {
	for target, want := range map[string]bool{
		"/": true, "/blog/post": true, "/robots.txt": true, "/sitemap_index.xml": true, "/favicon.ico": true,
		"/feed/": true, "/api/v1/market-report": false, "/wp-json/wc/v3/orders": false, "/img/a.png": false, "/mcp": true,
	} {
		r := httptest.NewRequest("GET", target, nil)
		if got := IsPublicWebResource(r); got != want {
			t.Errorf("%s: %v want %v", target, got, want)
		}
	}
	if IsPublicWebResource(httptest.NewRequest("POST", "/", nil)) {
		t.Error("POST is never public web")
	}
}
