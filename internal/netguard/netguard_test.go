package netguard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.100.100.100": false, "0.0.0.0": false, "::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "fd00::1": false, "fe80::1": false,
		"224.0.0.1": false, "198.18.0.1": false, "64:ff9b::7f00:1": false,
	} {
		if got := IsPublic(netip.MustParseAddr(s)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := Client(Options{AllowHTTP: true})
	_, err := c.Get(srv.URL)
	if err == nil || !errors.Is(err, ErrBlocked) {
		t.Fatalf("loopback request must be blocked, got %v", err)
	}
}

func TestClientRefusesPlainHTTP(t *testing.T) {
	c := Client(Options{})
	if _, err := c.Get("http://example.com/"); err == nil {
		t.Fatal("plain http must be refused")
	}
}
