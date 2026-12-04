package netguard

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsPublicBlocksIPv6ZoneAndSpecialRanges(t *testing.T) {
	for _, s := range []string{
		"::%lo",
		"fd00::1%eth0",
		"fe80::1%eth0",
		"64:ff9b::a9fe:a9fe%eth0",
		"2606:4700::1111%eth0", // any zone ID is non-public
		"::127.0.0.1",          // ::/96 deprecated IPv4-compatible
		"::ffff:0:127.0.0.1",   // ::ffff:0:0:0/96 IPv4-translated
	} {
		if IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("IsPublic(%q) = true, want false", s)
		}
	}
}

func TestNoRedirectsEnforced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer srv.Close()
	c := Client(Options{AllowHTTP: true, NoRedirects: true})
	// CheckRedirect itself must reject redirects even before network dial.
	if err := c.CheckRedirect(&http.Request{}, []*http.Request{{}}); err == nil {
		t.Fatal("CheckRedirect allowed redirect when NoRedirects is true")
	}
}
