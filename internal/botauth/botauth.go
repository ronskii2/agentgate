// Package botauth verifies Web Bot Auth signatures (SPEC §5.1.5) following
// draft-meunier-webbotauth-httpsig-protocol-02 on top of RFC 9421
// (SPEC_LOCK_NOTES W1, digest webbotauth-rfc9421.md §1.9).
//
// Keys come only from (a) key directories on the configured allowlist
// (identity.trusted_key_directories), fetched with the SSRF-safe netguard client, or
// (b) built-in JWKs from the configuration (identity.trusted_keys). A Signature-Agent
// URL outside the allowlist is never fetched.
package botauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ronskii2/agentgate/internal/httpsig"
	"github.com/ronskii2/agentgate/internal/netguard"
)

// Tag is the required tag parameter (P02:538).
const Tag = "web-bot-auth"

// WellKnownPath is the key directory location (P02:1250-1264).
const WellKnownPath = "/.well-known/http-message-signatures-directory"

// DirectoryMediaType is the required directory response media type (P02:901-903).
const DirectoryMediaType = "application/http-message-signatures-directory+json"

// Limits for directory fetches (P02:1098-1115) and freshness policy.
const (
	MaxDirectoryBytes = 256 << 10
	MaxDirectoryKeys  = 64
	MaxSignatureAge   = 24 * time.Hour
	ClockSkew         = 60 * time.Second
	NegativeTTL       = 5 * time.Minute
	DefaultTTL        = time.Hour
	MaxTTL            = 24 * time.Hour
	fetchTimeout      = 5 * time.Second
)

// Outcome of a verification (P02:1604-1617).
type Outcome string

// Outcomes.
const (
	None       Outcome = "none"       // no signature on the request
	Verified   Outcome = "verified"   // signature verified with a trusted key
	Invalid    Outcome = "invalid"    // signature present but wrong
	Unverified Outcome = "unverified" // signature could not be checked (unknown key, untrusted directory)
)

// Result describes a verification.
type Result struct {
	Outcome Outcome
	// Identity is the resolved directory URL, or "jwk-thumbprint:<keyid>" for
	// built-in keys (P02:397-408).
	Identity string
	KeyID    string
	Reason   string
}

// testKeyThumbprints are the RFC 9421 Appendix B.1 example keys; verifiers SHOULD
// reject them outside tests (P02:1131-1134).
var testKeyThumbprints = map[string]bool{
	"poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U": true, // test-key-ed25519
	"oD0HwocPBSfpNy5W3bpJeyFGY_IQ_YpqxSjQ3Yd-CLA": true, // test-key-rsa-pss
	"ydQXMtvbsOsZyFir-Y7A8t7fKEM1gbKPvyFkdpu4fvI": true, // test-key-ecc-p256
}

// IsTestKey reports whether a thumbprint belongs to a published example key.
func IsTestKey(thumbprint string) bool { return testKeyThumbprints[thumbprint] }

// Verifier verifies Web Bot Auth signatures.
type Verifier struct {
	trusted map[string]bool         // allowed directory origins
	builtin map[string]*httpsig.Key // thumbprint -> key
	// Client fetches directories; defaults to the netguard client (no redirects).
	Client *http.Client
	// Now is the clock (tests inject fixed times).
	Now func() time.Time
	// AllowTestKeys disables the rejection of RFC 9421 example keys (tests only).
	AllowTestKeys bool

	mu    sync.Mutex
	cache map[string]*dirEntry
}

type dirEntry struct {
	mu       sync.Mutex
	keys     map[string]*httpsig.Key
	expires  time.Time
	negUntil time.Time
	fetched  bool
}

// New creates a verifier for the allowlisted directory origins and built-in JWKs.
func New(directories []string, trustedKeys []string) (*Verifier, error) {
	v := &Verifier{
		trusted: map[string]bool{}, builtin: map[string]*httpsig.Key{}, cache: map[string]*dirEntry{},
		Client: netguard.Client(netguard.Options{Timeout: fetchTimeout, NoRedirects: true}),
		Now:    time.Now,
	}
	for _, d := range directories {
		o, err := NormalizeOrigin(d)
		if err != nil {
			return nil, fmt.Errorf("trusted_key_directories %q: %w", d, err)
		}
		v.trusted[o] = true
	}
	for i, k := range trustedKeys {
		key, err := httpsig.ParseJWK([]byte(k))
		if err != nil {
			return nil, fmt.Errorf("trusted_keys[%d]: %w", i, err)
		}
		v.builtin[key.Thumbprint] = key
	}
	return v, nil
}

// NormalizeOrigin validates a directory origin (P02:825-830): https scheme, no
// userinfo, query or fragment, and an empty or "/" path. It returns the ASCII
// serialization of the origin.
func NormalizeOrigin(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	if u.Scheme != "https" {
		return "", errors.New("scheme must be https")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("must be an origin (https://host[:port])")
	}
	host := strings.ToLower(u.Host)
	host = strings.TrimSuffix(host, ":443")
	return "https://" + host, nil
}

// Verify checks the Web Bot Auth signatures of r. scheme is the external scheme of
// the request (https behind a TLS terminator).
func (v *Verifier) Verify(ctx context.Context, r *http.Request, scheme string) Result {
	sigs, err := httpsig.ParseSignatures(r.Header)
	if errors.Is(err, httpsig.ErrNoSignature) {
		return Result{Outcome: None}
	}
	if err != nil {
		return Result{Outcome: Invalid, Reason: err.Error()}
	}
	if scheme != "https" {
		// Signatures received over plaintext are refused (P02:1013-1014).
		return Result{Outcome: Unverified, Reason: "signature received over plain HTTP"}
	}
	msg := httpsig.FromRequest(r, scheme)
	best := Result{Outcome: Unverified, Reason: "no web-bot-auth signature"}
	for _, s := range sigs {
		if s.StringParam("tag") != Tag {
			continue
		}
		res := v.verifyOne(ctx, r, msg, s)
		switch res.Outcome {
		case Verified:
			return res
		case Invalid:
			best = res
		case Unverified:
			if best.Outcome != Invalid {
				best = res
			}
		}
	}
	return best
}

func (v *Verifier) verifyOne(ctx context.Context, r *http.Request, msg httpsig.Message, s *httpsig.Signature) Result {
	keyid := s.StringParam("keyid")
	res := Result{KeyID: keyid}
	fail := func(o Outcome, reason string) Result { res.Outcome, res.Reason = o, reason; return res }
	created, okC := s.IntParam("created")
	expires, okE := s.IntParam("expires")
	if !okC || !okE || keyid == "" {
		return fail(Invalid, "created, expires and keyid are required")
	}
	if !s.Covers("@authority") && !s.Covers("@target-uri") {
		return fail(Invalid, "@authority or @target-uri must be covered")
	}
	now := v.Now()
	if time.Unix(expires, 0).Before(now) {
		return fail(Invalid, "signature expired")
	}
	if time.Unix(created, 0).After(now.Add(ClockSkew)) {
		return fail(Invalid, "created is in the future")
	}
	if now.Sub(time.Unix(created, 0)) > MaxSignatureAge {
		return fail(Invalid, "signature is older than 24h")
	}
	agent, err := signatureAgent(r.Header, s)
	if err != nil {
		return fail(Invalid, err.Error())
	}
	var key *httpsig.Key
	switch {
	case agent.typ != "directory":
		// jwks_uri / cimd are not supported: ignore the member (P02:597-602).
	case agent.origin != "" && v.trusted[agent.origin]:
		keys := v.directory(ctx, agent.origin)
		if k := keys[keyid]; k != nil {
			key = k
			res.Identity = agent.origin + WellKnownPath
		}
	}
	if key == nil {
		if k := v.builtin[keyid]; k != nil {
			key = k
			res.Identity = "jwk-thumbprint:" + keyid
		}
	}
	if key == nil {
		return fail(Unverified, "key not found in trusted directories or built-in keys")
	}
	if !v.AllowTestKeys && IsTestKey(key.Thumbprint) {
		return fail(Invalid, "published test key")
	}
	if j := key.JWK; (j.Nbf != nil && now.Unix() < *j.Nbf) || (j.Exp != nil && now.Unix() >= *j.Exp) {
		return fail(Invalid, "key is outside its nbf/exp window")
	}
	alg, err := httpsig.AlgorithmFor(key, s.StringParam("alg"))
	if err != nil {
		return fail(Invalid, err.Error())
	}
	base, err := httpsig.Base(msg, s)
	if err != nil {
		return fail(Invalid, err.Error())
	}
	if err := httpsig.Verify(alg, key.Public, base, s.Value); err != nil {
		return fail(Invalid, err.Error())
	}
	res.Outcome = Verified
	return res
}

type agentRef struct {
	origin string
	typ    string
}

// signatureAgent returns the Signature-Agent member covered by s (P02:591-639):
// exactly one covered "signature-agent";key=K (or the legacy bare form).
func signatureAgent(h http.Header, s *httpsig.Signature) (agentRef, error) {
	raw := strings.Join(h.Values("Signature-Agent"), ", ")
	if raw == "" {
		return agentRef{}, errors.New("Signature-Agent header is required")
	}
	var covered []httpsig.Item
	for _, it := range s.Input.Items {
		if n, _ := it.Value.(string); n == "signature-agent" {
			covered = append(covered, it)
		}
	}
	if len(covered) != 1 {
		return agentRef{}, errors.New("exactly one signature-agent component must be covered")
	}
	var item httpsig.Item
	if kv, ok := covered[0].Params.Get("key"); ok {
		d, err := httpsig.ParseDictionary(raw)
		if err != nil {
			return agentRef{}, fmt.Errorf("Signature-Agent: %w", err)
		}
		k, _ := kv.(string)
		m, ok := d.Get(k)
		if !ok || m.Item == nil {
			return agentRef{}, fmt.Errorf("Signature-Agent member %q is missing", k)
		}
		item = *m.Item
	} else {
		// Legacy sf-string form (P02:604-610).
		it, err := httpsig.ParseItem(raw)
		if err != nil {
			return agentRef{}, fmt.Errorf("Signature-Agent: %w", err)
		}
		item = it
	}
	u, ok := item.Value.(string)
	if !ok {
		return agentRef{}, errors.New("Signature-Agent value must be a string")
	}
	ref := agentRef{typ: "directory"}
	if t, ok := item.Params.Get("type"); ok {
		tok, _ := t.(httpsig.Token)
		ref.typ = string(tok)
	}
	if ref.typ == "directory" {
		if o, err := NormalizeOrigin(u); err == nil {
			ref.origin = o
		}
	}
	return ref, nil
}

// directory returns the keys of a trusted directory origin, fetching and caching it.
// A failed refresh keeps the previous keys (P02:1160-1166).
func (v *Verifier) directory(ctx context.Context, origin string) map[string]*httpsig.Key {
	v.mu.Lock()
	e := v.cache[origin]
	if e == nil {
		e = &dirEntry{}
		v.cache[origin] = e
	}
	v.mu.Unlock()
	e.mu.Lock() // coalesces concurrent fetches of one directory
	defer e.mu.Unlock()
	now := v.Now()
	if e.fetched && now.Before(e.expires) {
		return e.keys
	}
	if now.Before(e.negUntil) {
		return e.keys
	}
	keys, ttl, err := v.fetch(ctx, origin)
	if err != nil {
		e.negUntil = now.Add(NegativeTTL)
		return e.keys
	}
	e.keys, e.expires, e.fetched = keys, now.Add(ttl), true
	return e.keys
}

func (v *Verifier) fetch(ctx context.Context, origin string) (map[string]*httpsig.Key, time.Duration, error) {
	// Detach from client request cancellation so a client disconnect mid-fetch
	// cannot poison the shared negative directory cache for NegativeTTL.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, origin+WellKnownPath, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", DirectoryMediaType)
	resp, err := v.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("directory status %d", resp.StatusCode)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != DirectoryMediaType {
		return nil, 0, fmt.Errorf("directory media type %q", mt)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxDirectoryBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(body) > MaxDirectoryBytes {
		return nil, 0, errors.New("directory too large")
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil || set.Keys == nil {
		return nil, 0, errors.New("directory is not a JWK Set")
	}
	keys := map[string]*httpsig.Key{}
	for i, raw := range set.Keys {
		if i >= MaxDirectoryKeys {
			break
		}
		k, err := httpsig.ParseJWK(raw)
		if err != nil {
			continue // unknown or malformed keys are ignored (RFC 7517 §5)
		}
		keys[k.Thumbprint] = k
	}
	return keys, cacheTTL(resp.Header.Get("Cache-Control")), nil
}

func cacheTTL(cc string) time.Duration {
	for _, d := range strings.Split(cc, ",") {
		d = strings.TrimSpace(strings.ToLower(d))
		if v, ok := strings.CutPrefix(d, "max-age="); ok {
			if n, err := strconv.Atoi(v); err == nil {
				t := time.Duration(n) * time.Second
				if t < NegativeTTL {
					t = NegativeTTL
				}
				if t > MaxTTL {
					t = MaxTTL
				}
				return t
			}
		}
	}
	return DefaultTTL
}
