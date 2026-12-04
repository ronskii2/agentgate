package botauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronskii2/agentgate/internal/httpsig"
)

type signer struct {
	priv ed25519.PrivateKey
	jwk  httpsig.JWK
	kid  string
}

func newSigner(t *testing.T) signer {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	j := httpsig.JWK{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(pub)}
	kid, _ := httpsig.Thumbprint(j)
	return signer{priv: priv, jwk: j, kid: kid}
}

// sign adds Web Bot Auth headers covering @authority, @path and the agent member.
func (s signer) sign(t *testing.T, r *http.Request, agentURL string, created, expires int64) {
	t.Helper()
	r.Header.Set("Signature-Agent", fmt.Sprintf(`agent=%q`, agentURL))
	sig := &httpsig.Signature{Label: "sig1", Input: httpsig.InnerList{
		Items: []httpsig.Item{{Value: "@authority"}, {Value: "@path"}, {Value: "signature-agent", Params: httpsig.Params{{Key: "key", Value: "agent"}}}},
		Params: httpsig.Params{{Key: "created", Value: created}, {Key: "expires", Value: expires},
			{Key: "keyid", Value: s.kid}, {Key: "tag", Value: Tag}},
	}}
	base, err := httpsig.Base(httpsig.FromRequest(r, "https"), sig)
	if err != nil {
		t.Fatal(err)
	}
	in, _ := httpsig.SerializeInnerList(sig.Input)
	r.Header.Set("Signature-Input", "sig1="+in)
	r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, []byte(base)))+":")
}

func directoryServer(t *testing.T, keys []httpsig.JWK, mediaType string) (*httptest.Server, *atomic.Int64) {
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != WellKnownPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mediaType)
		w.Header().Set("Cache-Control", "max-age=600")
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestDirectoryVerification(t *testing.T) {
	s := newSigner(t)
	srv, hits := directoryServer(t, []httpsig.JWK{s.jwk}, DirectoryMediaType)
	v, err := New([]string{srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	v.Client = srv.Client()
	now := time.Now().Unix()

	r := httptest.NewRequest("GET", "https://shop.example/docs?x=1", nil)
	s.sign(t, r, srv.URL, now, now+300)
	res := v.Verify(context.Background(), r, "https")
	if res.Outcome != Verified || res.Identity != srv.URL+WellKnownPath || res.KeyID != s.kid {
		t.Fatalf("verify: %+v", res)
	}
	// Cached: a second request does not refetch.
	v.Verify(context.Background(), r, "https")
	if hits.Load() != 1 {
		t.Fatalf("directory fetched %d times", hits.Load())
	}

	t.Run("tampered path", func(t *testing.T) {
		r2 := r.Clone(context.Background())
		r2.URL.Path = "/admin"
		if res := v.Verify(context.Background(), r2, "https"); res.Outcome != Invalid {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("expired", func(t *testing.T) {
		r3 := httptest.NewRequest("GET", "https://shop.example/docs", nil)
		s.sign(t, r3, srv.URL, now-600, now-10)
		if res := v.Verify(context.Background(), r3, "https"); res.Outcome != Invalid {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("plain http", func(t *testing.T) {
		if res := v.Verify(context.Background(), r, "http"); res.Outcome != Unverified {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("unsigned", func(t *testing.T) {
		if res := v.Verify(context.Background(), httptest.NewRequest("GET", "/", nil), "https"); res.Outcome != None {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("unknown key in trusted directory", func(t *testing.T) {
		other := newSigner(t)
		r4 := httptest.NewRequest("GET", "https://shop.example/docs", nil)
		other.sign(t, r4, srv.URL, now, now+300)
		if res := v.Verify(context.Background(), r4, "https"); res.Outcome != Unverified {
			t.Fatalf("%+v", res)
		}
	})
}

func TestUntrustedDirectoryIsNeverFetched(t *testing.T) {
	s := newSigner(t)
	srv, hits := directoryServer(t, []httpsig.JWK{s.jwk}, DirectoryMediaType)
	v, _ := New(nil, nil)
	v.Client = srv.Client()
	r := httptest.NewRequest("GET", "https://shop.example/", nil)
	now := time.Now().Unix()
	s.sign(t, r, srv.URL, now, now+300)
	if res := v.Verify(context.Background(), r, "https"); res.Outcome != Unverified {
		t.Fatalf("%+v", res)
	}
	if hits.Load() != 0 {
		t.Fatal("a client-supplied Signature-Agent URL was fetched")
	}
}

func TestDirectoryMediaTypeAndSSRF(t *testing.T) {
	s := newSigner(t)
	srv, _ := directoryServer(t, []httpsig.JWK{s.jwk}, "application/json")
	v, _ := New([]string{srv.URL}, nil)
	v.Client = srv.Client()
	now := time.Now().Unix()
	r := httptest.NewRequest("GET", "https://shop.example/", nil)
	s.sign(t, r, srv.URL, now, now+300)
	if res := v.Verify(context.Background(), r, "https"); res.Outcome != Unverified {
		t.Fatalf("wrong media type accepted: %+v", res)
	}
	// The default client refuses loopback destinations even for a trusted origin.
	good, hits := directoryServer(t, []httpsig.JWK{s.jwk}, DirectoryMediaType)
	v2, _ := New([]string{good.URL}, nil)
	r2 := httptest.NewRequest("GET", "https://shop.example/", nil)
	s.sign(t, r2, good.URL, now, now+300)
	if res := v2.Verify(context.Background(), r2, "https"); res.Outcome != Unverified || hits.Load() != 0 {
		t.Fatalf("netguard did not block a loopback directory: %+v hits=%d", res, hits.Load())
	}
}

func TestBuiltinKeyAndP02Vector(t *testing.T) {
	// P02 Appendix E.2.1 (ed25519, deterministic), with the RFC 9421 test key as a
	// built-in key and a fixed clock.
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "testdata", "specs", "upstream", "webbotauth", "draft-meunier-webbotauth-httpsig-protocol-02.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	unwrap := func(from, to int) string {
		var out string
		for _, l := range lines[from-1 : to] {
			out = strings.TrimSuffix(out, `\`) + strings.TrimLeft(l, " ")
		}
		return out
	}
	sa := strings.TrimPrefix(unwrap(2023, 2023), "Signature-Agent: ")
	si := strings.TrimPrefix(unwrap(2024, 2030), "Signature-Input: ")
	sg := strings.TrimPrefix(unwrap(2031, 2031), "Signature: ")
	testJWK := `{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"}`
	v, err := New(nil, []string{testJWK})
	if err != nil {
		t.Fatal(err)
	}
	v.Now = func() time.Time { return time.Unix(1735689600, 0) }
	r := httptest.NewRequest("POST", "https://example.com/foo?param=Value&Pet=dog", strings.NewReader(`{"hello": "world"}`))
	r.Header.Set("Signature-Agent", sa)
	r.Header.Set("Signature-Input", si)
	r.Header.Set("Signature", sg)
	if res := v.Verify(context.Background(), r, "https"); res.Outcome != Invalid || res.Reason != "published test key" {
		t.Fatalf("test keys must be rejected by default: %+v", res)
	}
	v.AllowTestKeys = true
	res := v.Verify(context.Background(), r, "https")
	if res.Outcome != Verified || res.Identity != "jwk-thumbprint:poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U" {
		t.Fatalf("P02 E.2.1: %+v", res)
	}
	// The signature-agent value is covered: changing it breaks the signature.
	r.Header.Set("Signature-Agent", `agent2="https://evil.example"`)
	if res := v.Verify(context.Background(), r, "https"); res.Outcome != Invalid {
		t.Fatalf("modified Signature-Agent: %+v", res)
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Signer.Example":      "https://signer.example",
		"https://signer.example/":     "https://signer.example",
		"https://signer.example:443":  "https://signer.example",
		"https://signer.example:8443": "https://signer.example:8443",
	} {
		if got, err := NormalizeOrigin(in); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"http://signer.example", "https://signer.example/keys", "https://u@signer.example", "data:,x"} {
		if _, err := NormalizeOrigin(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
