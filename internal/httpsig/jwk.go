package httpsig

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
)

// JWK is the subset of RFC 7517 / RFC 8037 public key members used for HTTP
// signature verification.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv,omitempty"`
	X   string `json:"x,omitempty"`
	Y   string `json:"y,omitempty"`
	N   string `json:"n,omitempty"`
	E   string `json:"e,omitempty"`
	Alg    string   `json:"alg,omitempty"`
	Use    string   `json:"use,omitempty"`
	KeyOps []string `json:"key_ops,omitempty"`
	Kid    string   `json:"kid,omitempty"`
	// D is rejected: private keys must never be configured as trusted keys.
	D   string `json:"d,omitempty"`
	Nbf *int64 `json:"nbf,omitempty"`
	Exp *int64 `json:"exp,omitempty"`
}

// Key is a parsed public key with its RFC 7638 thumbprint.
type Key struct {
	JWK        JWK
	Public     crypto.PublicKey
	Thumbprint string
}

// ParseJWK parses a public JWK.
func ParseJWK(b []byte) (*Key, error) {
	var j JWK
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	return j.Key()
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// Key converts the JWK to a public key.
func (j JWK) Key() (*Key, error) {
	if j.D != "" {
		return nil, errors.New("JWK contains private key material")
	}
	if j.Use != "" && j.Use != "sig" {
		return nil, fmt.Errorf("JWK use %q is not permitted for signatures", j.Use)
	}
	if len(j.KeyOps) > 0 {
		ok := false
		for _, op := range j.KeyOps {
			if op == "verify" {
				ok = true
				break
			}
		}
		if !ok {
			return nil, errors.New("JWK key_ops does not allow verify")
		}
	}
	k := &Key{JWK: j}
	switch j.Kty {
	case "OKP":
		if j.Crv != "Ed25519" {
			return nil, fmt.Errorf("unsupported OKP curve %q", j.Crv)
		}
		x, err := b64(j.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			return nil, errors.New("invalid Ed25519 x")
		}
		k.Public = ed25519.PublicKey(x)
	case "EC":
		var c elliptic.Curve
		switch j.Crv {
		case "P-256":
			c = elliptic.P256()
		case "P-384":
			c = elliptic.P384()
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", j.Crv)
		}
		x, err1 := b64(j.X)
		y, err2 := b64(j.Y)
		if err1 != nil || err2 != nil {
			return nil, errors.New("invalid EC coordinates")
		}
		pub := &ecdsa.PublicKey{Curve: c, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !c.IsOnCurve(pub.X, pub.Y) {
			return nil, errors.New("EC point is not on the curve")
		}
		k.Public = pub
	case "RSA":
		n, err1 := b64(j.N)
		e, err2 := b64(j.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			return nil, errors.New("invalid RSA parameters")
		}
		ev := 0
		for _, c := range e {
			ev = ev<<8 | int(c)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: ev}
		if pub.N.BitLen() < 2048 {
			return nil, errors.New("RSA keys shorter than 2048 bits are not accepted")
		}
		k.Public = pub
	default:
		return nil, fmt.Errorf("unsupported kty %q", j.Kty)
	}
	t, err := Thumbprint(j)
	if err != nil {
		return nil, err
	}
	k.Thumbprint = t
	return k, nil
}

// Thumbprint computes the base64url SHA-256 JWK thumbprint (RFC 7638 §3; RFC 8037
// Appendix A.3 for OKP): required members only, lexicographic order, no whitespace.
func Thumbprint(j JWK) (string, error) {
	var canon string
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	switch j.Kty {
	case "OKP":
		canon = `{"crv":` + q(j.Crv) + `,"kty":"OKP","x":` + q(j.X) + `}`
	case "EC":
		canon = `{"crv":` + q(j.Crv) + `,"kty":"EC","x":` + q(j.X) + `,"y":` + q(j.Y) + `}`
	case "RSA":
		canon = `{"e":` + q(j.E) + `,"kty":"RSA","n":` + q(j.N) + `}`
	default:
		return "", fmt.Errorf("unsupported kty %q", j.Kty)
	}
	h := sha256.Sum256([]byte(canon))
	return base64.RawURLEncoding.EncodeToString(h[:]), nil
}

// AlgorithmFor determines the RFC 9421 algorithm from the key type and the optional
// alg signature parameter; they must agree (RFC 9421 §3.2 step 6). RSA keys need an
// explicit alg because the key alone does not distinguish PSS from PKCS#1 v1.5.
func AlgorithmFor(k *Key, algParam string) (string, error) {
	var implied string
	switch pub := k.Public.(type) {
	case ed25519.PublicKey:
		implied = AlgEd25519
	case *ecdsa.PublicKey:
		if pub.Curve.Params().Name == "P-256" {
			implied = AlgECDSAP256SHA256
		} else {
			implied = AlgECDSAP384SHA384
		}
	case *rsa.PublicKey:
		switch algParam {
		case AlgRSAPSSSHA512, AlgRSAv15SHA256:
			return algParam, nil
		case "":
			return "", errors.New("RSA keys require an explicit alg parameter")
		}
		return "", fmt.Errorf("alg %q does not match an RSA key", algParam)
	}
	if algParam != "" && algParam != implied {
		return "", fmt.Errorf("alg %q does not match the key (%s)", algParam, implied)
	}
	return implied, nil
}
