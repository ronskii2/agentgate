package httpsig

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
)

// Message is the request view used to build signature bases (RFC 9421 §2).
type Message struct {
	Method string
	// Scheme is the lowercase request scheme ("https" behind a TLS terminator).
	Scheme string
	// Authority is the Host (host[:port]).
	Authority string
	// RequestURI is the request-target in origin-form (path and query, not decoded).
	RequestURI string
	Header     http.Header
}

// FromRequest builds a Message from an incoming request. scheme is the external
// scheme as seen by the client.
func FromRequest(r *http.Request, scheme string) Message {
	return Message{Method: r.Method, Scheme: scheme, Authority: r.Host, RequestURI: r.URL.RequestURI(), Header: r.Header}
}

// Signature is one parsed signature (a label present in both Signature-Input and
// Signature).
type Signature struct {
	Label   string
	Input   InnerList // covered components + signature parameters
	Value   []byte
	created int64
}

// Param returns a signature parameter.
func (s *Signature) Param(name string) (any, bool) { return s.Input.Params.Get(name) }

// StringParam returns a String signature parameter.
func (s *Signature) StringParam(name string) string {
	v, _ := s.Input.Params.Get(name)
	str, _ := v.(string)
	return str
}

// IntParam returns an Integer signature parameter.
func (s *Signature) IntParam(name string) (int64, bool) {
	v, ok := s.Input.Params.Get(name)
	if !ok {
		return 0, false
	}
	n, ok := v.(int64)
	return n, ok
}

// Covers reports whether the signature covers the component name with the given
// parameters (exact parameter set).
func (s *Signature) Covers(name string, params ...Param) bool {
	for _, it := range s.Input.Items {
		if n, _ := it.Value.(string); n == name && paramsEqual(it.Params, params) {
			return true
		}
	}
	return false
}

// CoversAny reports whether the signature covers the component name with any
// parameter set (for example "signature-agent" with or without ;key=...).
func (s *Signature) CoversAny(name string) bool {
	for _, it := range s.Input.Items {
		if n, _ := it.Value.(string); n == name {
			return true
		}
	}
	return false
}

func paramsEqual(a Params, b []Param) bool {
	if len(a) != len(b) {
		return false
	}
	for _, p := range b {
		v, ok := a.Get(p.Key)
		if !ok || fmt.Sprint(v) != fmt.Sprint(p.Value) {
			return false
		}
	}
	return true
}

// ErrNoSignature means the request carries no Signature / Signature-Input fields.
var ErrNoSignature = errors.New("no signature")

// ParseSignatures parses Signature-Input and Signature (RFC 9421 §4). Every label
// must appear in both fields.
func ParseSignatures(h http.Header) ([]*Signature, error) {
	si, sg := h.Values("Signature-Input"), h.Values("Signature")
	if len(si) == 0 && len(sg) == 0 {
		return nil, ErrNoSignature
	}
	inputs, err := ParseDictionary(strings.Join(si, ", "))
	if err != nil {
		return nil, fmt.Errorf("Signature-Input: %w", err)
	}
	sigs, err := ParseDictionary(strings.Join(sg, ", "))
	if err != nil {
		return nil, fmt.Errorf("Signature: %w", err)
	}
	if len(inputs) != len(sigs) {
		return nil, errors.New("Signature and Signature-Input labels differ")
	}
	var out []*Signature
	for _, in := range inputs {
		sm, ok := sigs.Get(in.Key)
		if !ok || in.List == nil || sm.Item == nil {
			return nil, fmt.Errorf("label %q: malformed signature fields", in.Key)
		}
		b, ok := sm.Item.Value.([]byte)
		if !ok {
			return nil, fmt.Errorf("label %q: signature is not a byte sequence", in.Key)
		}
		for _, it := range in.List.Items {
			if _, ok := it.Value.(string); !ok {
				return nil, fmt.Errorf("label %q: component identifiers must be strings", in.Key)
			}
		}
		out = append(out, &Signature{Label: in.Key, Input: *in.List, Value: b})
	}
	return out, nil
}

// Base builds the signature base for sig over m (RFC 9421 §2.5).
func Base(m Message, sig *Signature) (string, error) {
	var b strings.Builder
	seen := map[string]bool{}
	for _, it := range sig.Input.Items {
		id, err := SerializeItem(it)
		if err != nil {
			return "", err
		}
		if seen[id] {
			return "", fmt.Errorf("duplicate component %s", id)
		}
		seen[id] = true
		v, err := componentValue(m, it)
		if err != nil {
			return "", fmt.Errorf("component %s: %w", id, err)
		}
		if strings.ContainsAny(v, "\n\r") {
			return "", fmt.Errorf("component %s contains a newline", id)
		}
		b.WriteString(id)
		b.WriteString(": ")
		b.WriteString(v)
		b.WriteByte('\n')
	}
	params, err := SerializeInnerList(sig.Input)
	if err != nil {
		return "", err
	}
	b.WriteString(`"@signature-params": `)
	b.WriteString(params)
	out := b.String()
	for i := 0; i < len(out); i++ {
		if out[i] > 0x7e {
			return "", errors.New("non-ASCII signature base")
		}
	}
	return out, nil
}

func componentValue(m Message, it Item) (string, error) {
	name := it.Value.(string)
	for _, p := range it.Params {
		switch p.Key {
		case "sf", "key", "bs", "name":
		case "req":
			return "", errors.New("req is not allowed when the target message is a request")
		case "tr":
			return "", errors.New("trailers are not supported")
		default:
			return "", fmt.Errorf("unknown component parameter %q", p.Key)
		}
	}
	if strings.HasPrefix(name, "@") {
		return derivedValue(m, name, it.Params)
	}
	if name != strings.ToLower(name) {
		return "", errors.New("field names must be lowercase")
	}
	vals := m.Header.Values(name)
	if len(vals) == 0 {
		return "", errors.New("field is missing")
	}
	_, sf := it.Params.Get("sf")
	keyV, hasKey := it.Params.Get("key")
	_, bs := it.Params.Get("bs")
	if bs && (sf || hasKey) {
		return "", errors.New("bs cannot be combined with sf or key")
	}
	if bs {
		var parts []string
		for _, v := range vals {
			s, _ := SerializeBareItem([]byte(strings.TrimSpace(v)))
			parts = append(parts, s)
		}
		return strings.Join(parts, ", "), nil
	}
	canon := make([]string, len(vals))
	for i, v := range vals {
		canon[i] = strings.TrimSpace(v)
	}
	joined := strings.Join(canon, ", ")
	if hasKey {
		key, ok := keyV.(string)
		if !ok {
			return "", errors.New("key parameter must be a string")
		}
		d, err := ParseDictionary(joined)
		if err != nil {
			return "", err
		}
		mem, ok := d.Get(key)
		if !ok {
			return "", fmt.Errorf("dictionary member %q is missing", key)
		}
		return SerializeMemberValue(mem)
	}
	if sf {
		// The structured type must be known; only Dictionary fields are used here.
		d, err := ParseDictionary(joined)
		if err != nil {
			return "", err
		}
		return SerializeDictionary(d)
	}
	return joined, nil
}

func derivedValue(m Message, name string, params Params) (string, error) {
	path, query := m.RequestURI, ""
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path, query = path[:i], path[i+1:]
	}
	hasQuery := strings.Contains(m.RequestURI, "?")
	switch name {
	case "@method":
		return m.Method, nil
	case "@authority":
		return authority(m.Scheme, m.Authority), nil
	case "@scheme":
		return strings.ToLower(m.Scheme), nil
	case "@target-uri":
		return strings.ToLower(m.Scheme) + "://" + authority(m.Scheme, m.Authority) + m.RequestURI, nil
	case "@request-target":
		return m.RequestURI, nil
	case "@path":
		if path == "" {
			return "/", nil
		}
		return path, nil
	case "@query":
		if !hasQuery {
			return "?", nil
		}
		return "?" + query, nil
	case "@query-param":
		nv, ok := params.Get("name")
		n, _ := nv.(string)
		if !ok || n == "" {
			return "", errors.New("@query-param requires name")
		}
		want, err := url.QueryUnescape(n)
		if err != nil {
			return "", err
		}
		var found []string
		for _, pair := range strings.Split(query, "&") {
			if pair == "" {
				continue
			}
			k, v, _ := strings.Cut(pair, "=")
			dk, err1 := url.QueryUnescape(k)
			dv, err2 := url.QueryUnescape(v)
			if err1 != nil || err2 != nil {
				return "", errors.New("bad query encoding")
			}
			if dk == want {
				found = append(found, dv)
			}
		}
		if len(found) != 1 {
			return "", fmt.Errorf("query parameter %q must occur exactly once", want)
		}
		return formEncode(found[0]), nil
	case "@status":
		return "", errors.New("@status is not allowed in a request")
	case "@signature-params":
		return "", errors.New("@signature-params must not be covered")
	}
	return "", fmt.Errorf("unknown derived component %s", name)
}

func authority(scheme, host string) string {
	h := strings.ToLower(host)
	if (scheme == "https" && strings.HasSuffix(h, ":443")) || (scheme == "http" && strings.HasSuffix(h, ":80")) {
		h = h[:strings.LastIndexByte(h, ':')]
	}
	return h
}

// formEncode applies RFC 9421 §2.2.8 percent-encoding for @query-param values:
// spaces are encoded as %20 (never '+').
func formEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '*' || c == '-' || c == '.' || c == '_' || (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// Algorithms of the RFC 9421 registry accepted by this package (HMAC is excluded:
// Web Bot Auth forbids it and AgentGate holds no shared secrets).
const (
	AlgRSAPSSSHA512    = "rsa-pss-sha512"
	AlgRSAv15SHA256    = "rsa-v1_5-sha256"
	AlgECDSAP256SHA256 = "ecdsa-p256-sha256"
	AlgECDSAP384SHA384 = "ecdsa-p384-sha384"
	AlgEd25519         = "ed25519"
)

// Verify verifies sig over base with key and alg (RFC 9421 §3.3).
func Verify(alg string, key crypto.PublicKey, base string, sig []byte) error {
	data := []byte(base)
	switch alg {
	case AlgRSAPSSSHA512:
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return errors.New("rsa-pss-sha512 requires an RSA key")
		}
		h := sha512.Sum512(data)
		return rsa.VerifyPSS(k, crypto.SHA512, h[:], sig, &rsa.PSSOptions{SaltLength: 64, Hash: crypto.SHA512})
	case AlgRSAv15SHA256:
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return errors.New("rsa-v1_5-sha256 requires an RSA key")
		}
		h := sha256.Sum256(data)
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig)
	case AlgECDSAP256SHA256, AlgECDSAP384SHA384:
		k, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return errors.New(alg + " requires an EC key")
		}
		var digest []byte
		size := 32
		if alg == AlgECDSAP256SHA256 {
			if k.Curve.Params().Name != "P-256" {
				return errors.New("key is not P-256")
			}
			h := sha256.Sum256(data)
			digest = h[:]
		} else {
			if k.Curve.Params().Name != "P-384" {
				return errors.New("key is not P-384")
			}
			h := sha512.Sum384(data)
			digest, size = h[:], 48
		}
		if len(sig) != 2*size {
			return errors.New("ECDSA signature must be raw r||s")
		}
		r, s := new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:])
		if !ecdsa.Verify(k, digest, r, s) {
			return errors.New("ECDSA signature invalid")
		}
		return nil
	case AlgEd25519:
		k, ok := key.(ed25519.PublicKey)
		if !ok {
			return errors.New("ed25519 requires an Ed25519 key")
		}
		if !ed25519.Verify(k, data, sig) {
			return errors.New("Ed25519 signature invalid")
		}
		return nil
	}
	return fmt.Errorf("algorithm %q is not allowed", alg)
}
