package commerce

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ronskii2/agentgate/internal/httpsig"
	"github.com/ronskii2/agentgate/internal/netguard"
)

// UCP message signatures (digest ucp.md §3; SPEC_LOCK_NOTES U1, U2): ES256 keys,
// raw r||s signatures, RFC 9530 Content-Digest over raw body bytes.

// Signer is the business ES256 signing key (identity.ucp_signing_key_file).
type Signer struct {
	Key *ecdsa.PrivateKey
	Kid string
}

// LoadOrCreateSigner reads a PEM EC P-256 private key, creating it (0600) if the
// file does not exist.
func LoadOrCreateSigner(path string) (*Signer, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		k, gerr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		der, merr := x509.MarshalPKCS8PrivateKey(k)
		if merr != nil {
			return nil, merr
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("%s: no PEM block", path)
	}
	var key *ecdsa.PrivateKey
	switch blk.Type {
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(blk.Bytes)
	default:
		var k any
		k, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
		if err == nil {
			var ok bool
			if key, ok = k.(*ecdsa.PrivateKey); !ok {
				err = errors.New("not an EC key")
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: ES256 requires a P-256 key", path)
	}
	s := &Signer{Key: key}
	tp, err := httpsig.Thumbprint(s.publicJWK())
	if err != nil {
		return nil, err
	}
	s.Kid = tp
	return s, nil
}

func (s *Signer) publicJWK() httpsig.JWK {
	pad := func(b []byte) string {
		out := make([]byte, 32)
		copy(out[32-len(b):], b)
		return base64.RawURLEncoding.EncodeToString(out)
	}
	return httpsig.JWK{Kty: "EC", Crv: "P-256", X: pad(s.Key.X.Bytes()), Y: pad(s.Key.Y.Bytes())}
}

// PublicJWK is the profile keys[] entry (profile.json:9-86).
func (s *Signer) PublicJWK() map[string]string {
	j := s.publicJWK()
	return map[string]string{"kid": s.Kid, "kty": j.Kty, "crv": j.Crv, "x": j.X, "y": j.Y, "use": "sig", "alg": "ES256"}
}

// ContentDigest returns the RFC 9530 sha-256 Content-Digest value.
func ContentDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

// checkContentDigest verifies a Content-Digest header against the body.
func checkContentDigest(h string, body []byte) bool {
	d, err := httpsig.ParseDictionary(h)
	if err != nil {
		return false
	}
	m, ok := d.Get("sha-256")
	if !ok || m.Item == nil {
		return false
	}
	b, ok := m.Item.Value.([]byte)
	sum := sha256.Sum256(body)
	return ok && string(b) == string(sum[:])
}

// SignRequest signs an outgoing request (webhooks) with label sig1, covering
// @method @authority @path, ucp-agent and, with a body, content-digest and
// content-type (signatures.md:426-448).
func (s *Signer) SignRequest(req *http.Request, body []byte) error {
	comps := []string{"@method", "@authority", "@path"}
	if req.URL.RawQuery != "" {
		comps = append(comps, "@query")
	}
	for _, h := range []string{"ucp-agent", "idempotency-key", "webhook-id", "webhook-timestamp"} {
		if req.Header.Get(h) != "" {
			comps = append(comps, h)
		}
	}
	if body != nil {
		req.Header.Set("Content-Digest", ContentDigest(body))
		comps = append(comps, "content-digest", "content-type")
	}
	now := time.Now().Unix()
	il := httpsig.InnerList{Params: httpsig.Params{{Key: "created", Value: now}, {Key: "expires", Value: now + 300}, {Key: "keyid", Value: s.Kid}}}
	for _, c := range comps {
		il.Items = append(il.Items, httpsig.Item{Value: c})
	}
	sig := &httpsig.Signature{Label: "sig1", Input: il}
	m := httpsig.Message{Method: req.Method, Scheme: req.URL.Scheme, Authority: req.URL.Host, RequestURI: req.URL.RequestURI(), Header: req.Header}
	base, err := httpsig.Base(m, sig)
	if err != nil {
		return err
	}
	h := sha256.Sum256([]byte(base))
	r, sv, err := ecdsa.Sign(rand.Reader, s.Key, h[:])
	if err != nil {
		return err
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sv.FillBytes(raw[32:])
	in, err := httpsig.SerializeInnerList(il)
	if err != nil {
		return err
	}
	req.Header.Set("Signature-Input", "sig1="+in)
	req.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(raw)+":")
	return nil
}

// ---- platform profiles and request verification ----

// platformProfile is the subset of a platform profile used by the business.
type platformProfile struct {
	UCP struct {
		Version      string                       `json:"version"`
		Capabilities map[string][]json.RawMessage `json:"capabilities"`
	} `json:"ucp"`
	Keys []httpsig.JWK `json:"keys"`
}

type cachedProfile struct {
	p       *platformProfile
	fetched time.Time
}

const (
	maxProfileCache = 128
	maxUCPSigAge    = 24 * time.Hour
	ucpClockSkew    = 60 * time.Second
)

// UCPAuth verifies UCP platform requests.
type UCPAuth struct {
	// Origins are trusted platform profile origins (identity.trusted_key_directories).
	Origins []string
	// ExactURLs are full profile URLs allowed when a configured directory specifies a path.
	ExactURLs map[string]bool
	// Keys are trusted platform keys by kid (commerce.ucp.trusted_platform_keys).
	Keys map[string]*httpsig.Key
	// Fetch retrieves a profile; replaceable in tests.
	Fetch func(ctx context.Context, u string) (*platformProfile, error)

	mu    sync.Mutex
	cache map[string]cachedProfile
}

// NewUCPAuth builds the verifier from configuration.
func NewUCPAuth(directories, keys []string) (*UCPAuth, error) {
	a := &UCPAuth{ExactURLs: map[string]bool{}, Keys: map[string]*httpsig.Key{}, cache: map[string]cachedProfile{}}
	for _, d := range directories {
		u, err := url.Parse(d)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("trusted_key_directories: %q is not an https URL", d)
		}
		origin := "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
		if u.Path != "" && u.Path != "/" {
			a.ExactURLs[origin+u.Path] = true
		} else {
			a.Origins = append(a.Origins, origin)
		}
	}
	for i, k := range keys {
		key, err := httpsig.ParseJWK([]byte(k))
		if err != nil {
			return nil, fmt.Errorf("commerce.ucp.trusted_platform_keys[%d]: %w", i, err)
		}
		kid := key.JWK.Kid
		if kid == "" {
			kid = key.Thumbprint
		}
		a.Keys[kid] = key
	}
	client := netguard.Client(netguard.Options{Timeout: 10 * time.Second, NoRedirects: true})
	a.Fetch = func(ctx context.Context, u string) (*platformProfile, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("profile %s: HTTP %d", u, resp.StatusCode)
		}
		var p platformProfile
		if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&p); err != nil {
			return nil, fmt.Errorf("profile %s: %w", u, err)
		}
		return &p, nil
	}
	return a, nil
}

func (a *UCPAuth) trusted(profile string) bool {
	u, err := url.Parse(profile)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if strings.Contains(u.Path, "..") {
		return false
	}
	origin := "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	if a.ExactURLs[origin+u.Path] {
		return true
	}
	// When only an origin is allowlisted, restrict fetches to /.well-known/ paths so
	// arbitrary user-controlled JSON on the same domain cannot supply signing keys.
	if !strings.HasPrefix(u.Path, "/.well-known/") {
		return false
	}
	for _, o := range a.Origins {
		if o == origin {
			return true
		}
	}
	return false
}

// profile returns a cached platform profile (TTL 5 min; force refresh at most
// once a minute on an unknown kid, overview/index.md:1509-1536).
func (a *UCPAuth) profile(ctx context.Context, u string, force bool) (*platformProfile, error) {
	a.mu.Lock()
	c, ok := a.cache[u]
	a.mu.Unlock()
	age := time.Since(c.fetched)
	if ok && age < 5*time.Minute && (!force || age < time.Minute) {
		return c.p, nil
	}
	p, err := a.Fetch(ctx, u)
	if err != nil {
		if ok {
			return c.p, nil
		}
		return nil, err
	}
	a.mu.Lock()
	if len(a.cache) >= maxProfileCache {
		// Evict expired entries first, else clear to bound memory.
		now := time.Now()
		for k, v := range a.cache {
			if now.Sub(v.fetched) >= 5*time.Minute {
				delete(a.cache, k)
			}
		}
		if len(a.cache) >= maxProfileCache {
			a.cache = map[string]cachedProfile{}
		}
	}
	a.cache[u] = cachedProfile{p: p, fetched: time.Now()}
	a.mu.Unlock()
	return p, nil
}

// ucpFailure is a UCP protocol error (overview/index.md:1085-1099).
type ucpFailure struct {
	Status int
	Code   string
	Msg    string
}

// ParseUCPAgent returns the profile URL of a UCP-Agent header.
func ParseUCPAgent(h string) (string, bool) {
	d, err := httpsig.ParseDictionary(h)
	if err != nil {
		return "", false
	}
	m, ok := d.Get("profile")
	if !ok || m.Item == nil {
		return "", false
	}
	s, ok := m.Item.Value.(string)
	if !ok || !strings.HasPrefix(s, "https://") {
		return "", false
	}
	return s, true
}

// verified is the authenticated platform.
type verified struct {
	identity string           // profile URL or "key:<kid>"
	profile  *platformProfile // nil when the key came from configuration
}

// Verify authenticates a request (Identity Resolution Algorithm,
// overview/index.md:1586-1694; pseudocode signatures.md:676-743).
func (a *UCPAuth) Verify(ctx context.Context, r *http.Request, scheme string, body []byte) (*verified, *ucpFailure) {
	agent, ok := ParseUCPAgent(r.Header.Get("UCP-Agent"))
	if !ok {
		return nil, &ucpFailure{400, "invalid_profile_url", "the UCP-Agent header must carry profile=\"https://...\""}
	}
	sigs, err := httpsig.ParseSignatures(r.Header)
	if errors.Is(err, httpsig.ErrNoSignature) {
		return nil, &ucpFailure{401, "signature_missing", "requests must carry an RFC 9421 signature"}
	}
	if err != nil {
		return nil, &ucpFailure{401, "signature_invalid", err.Error()}
	}
	// signatures.md:724-727: check Content-Digest whenever a body is present OR
	// whenever Content-Digest was sent (prevents body-stripping replay attacks).
	cd := r.Header.Get("Content-Digest")
	if len(body) > 0 || cd != "" {
		if cd == "" || !checkContentDigest(cd, body) {
			return nil, &ucpFailure{400, "digest_mismatch", "Content-Digest is missing or does not match the body"}
		}
	}
	isTrusted := a.trusted(agent)
	if !isTrusted && len(a.Keys) == 0 {
		return nil, &ucpFailure{403, "profile_not_trusted", "the platform profile is not on this store's allowlist"}
	}
	m := httpsig.FromRequest(r, scheme)
	now := time.Now()
	var prof *platformProfile
	var profFetched bool
	fail := &ucpFailure{401, "key_not_found", "no trusted key matches the signature keyid"}
	for _, sig := range sigs {
		tag := sig.StringParam("tag")
		if tag != "" && tag != "web-bot-auth" {
			continue
		}
		created, okC := sig.IntParam("created")
		expires, okE := sig.IntParam("expires")
		// Per the frozen UCP specification, created and expires are mandatory for
		// Web Bot Auth signatures (tag="web-bot-auth") and optional on plain UCP
		// RFC 9421 signatures; when present, their bounds are always enforced.
		if tag == "web-bot-auth" && (!okC || !okE) {
			fail = &ucpFailure{401, "signature_invalid", "created and expires signature parameters are required for web-bot-auth"}
			continue
		}
		if okE && time.Unix(expires, 0).Before(now) {
			fail = &ucpFailure{401, "signature_invalid", "the signature has expired"}
			continue
		}
		if okC && time.Unix(created, 0).After(now.Add(ucpClockSkew)) {
			fail = &ucpFailure{401, "signature_invalid", "signature created time is in the future"}
			continue
		}
		if okC && now.Sub(time.Unix(created, 0)) > maxUCPSigAge {
			fail = &ucpFailure{401, "signature_invalid", "signature is older than 24h"}
			continue
		}
		if okC && okE && (expires <= created || time.Unix(expires, 0).Sub(time.Unix(created, 0)) > maxUCPSigAge) {
			fail = &ucpFailure{401, "signature_invalid", "signature lifetime exceeds 24h"}
			continue
		}
		if !coverageOK(sig, r, body) {
			fail = &ucpFailure{401, "signature_invalid", "the signature does not cover the required components"}
			continue
		}
		kid := sig.StringParam("keyid")
		if isTrusted && !profFetched {
			profFetched = true
			prof, err = a.profile(ctx, agent, false)
			if err != nil && len(a.Keys) == 0 {
				return nil, &ucpFailure{424, "profile_unreachable", "the platform profile could not be fetched"}
			}
		}
		key, fromProfile := a.lookup(ctx, agent, prof, kid)
		if key == nil {
			continue
		}
		alg, err := httpsig.AlgorithmFor(key, sig.StringParam("alg"))
		if err != nil {
			fail = &ucpFailure{400, "algorithm_unsupported", err.Error()}
			continue
		}
		base, err := httpsig.Base(m, sig)
		if err != nil {
			fail = &ucpFailure{401, "signature_invalid", err.Error()}
			continue
		}
		if err := httpsig.Verify(alg, key.Public, base, sig.Value); err != nil {
			fail = &ucpFailure{401, "signature_invalid", "signature verification failed"}
			continue
		}
		if fromProfile {
			return &verified{identity: agent, profile: prof}, nil
		}
		return &verified{identity: "key:" + kid}, nil
	}
	return nil, fail
}

func (a *UCPAuth) lookup(ctx context.Context, agent string, prof *platformProfile, kid string) (*httpsig.Key, bool) {
	find := func(p *platformProfile) *httpsig.Key {
		if p == nil {
			return nil
		}
		for _, j := range p.Keys {
			if j.Kid == kid && kid != "" {
				if k, err := j.Key(); err == nil {
					return k
				}
			}
		}
		return nil
	}
	if k := find(prof); k != nil {
		return k, true
	}
	if prof != nil {
		if p2, err := a.profile(ctx, agent, true); err == nil && p2 != prof {
			if k := find(p2); k != nil {
				return k, true
			}
		}
	}
	if k, ok := a.Keys[kid]; ok {
		return k, false
	}
	return nil, false
}

// coverageOK enforces the covered components of signatures.md:426-448.
func coverageOK(sig *httpsig.Signature, r *http.Request, body []byte) bool {
	need := []string{"@method", "@authority", "@path"}
	if r.URL.RawQuery != "" {
		need = append(need, "@query")
	}
	for _, h := range []string{"ucp-agent", "idempotency-key"} {
		if r.Header.Get(h) != "" {
			need = append(need, h)
		}
	}
	if r.Header.Get("signature-agent") != "" && !sig.CoversAny("signature-agent") {
		return false
	}
	if len(body) > 0 {
		need = append(need, "content-digest", "content-type")
	} else if r.Header.Get("Content-Digest") != "" {
		need = append(need, "content-digest")
	}
	for _, n := range need {
		if !sig.Covers(n) {
			return false
		}
	}
	return true
}

// webhookURL returns the order webhook URL of a platform profile
// (order.json#/$defs/platform_schema).
func (p *platformProfile) webhookURL() string {
	if p == nil {
		return ""
	}
	for _, raw := range p.UCP.Capabilities["dev.ucp.shopping.order"] {
		var e struct {
			Config struct {
				WebhookURL string `json:"webhook_url"`
			} `json:"config"`
		}
		if json.Unmarshal(raw, &e) == nil && strings.HasPrefix(e.Config.WebhookURL, "https://") {
			return e.Config.WebhookURL
		}
	}
	return ""
}

// capabilityVersions returns the versions a platform lists for a capability.
func (p *platformProfile) capabilityVersions(name string) []string {
	var out []string
	for _, raw := range p.UCP.Capabilities[name] {
		var e struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(raw, &e) == nil {
			out = append(out, e.Version)
		}
	}
	return out
}
