package httpsig

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestJWKRejectsEncryptionUse(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pad := func(b []byte) string {
		out := make([]byte, 32)
		copy(out[32-len(b):], b)
		return base64.RawURLEncoding.EncodeToString(out)
	}
	encJWK, _ := json.Marshal(map[string]any{
		"kty": "EC", "crv": "P-256", "x": pad(k.X.Bytes()), "y": pad(k.Y.Bytes()), "use": "enc",
	})
	if _, err := ParseJWK(encJWK); err == nil {
		t.Fatal("expected JWK with use=enc to be rejected")
	}
	sigJWK, _ := json.Marshal(map[string]any{
		"kty": "EC", "crv": "P-256", "x": pad(k.X.Bytes()), "y": pad(k.Y.Bytes()), "use": "sig",
	})
	if _, err := ParseJWK(sigJWK); err != nil {
		t.Fatalf("valid sig JWK rejected: %v", err)
	}
}

func TestQueryParamEncodesSpaceAsPercent20(t *testing.T) {
	// RFC 9421 §2.2.8 normative example: bar=with+plus+whitespace -> with%20plus%20whitespace.
	msg := Message{
		Method:     "GET",
		Scheme:     "https",
		Authority:  "www.example.com",
		RequestURI: "/parameters?var=this%20is%20a%20big%0Amultiline%20value&bar=with+plus+whitespace",
		Header:     http.Header{},
	}
	sig := &Signature{
		Label: "sig1",
		Input: InnerList{
			Items: []Item{
				{Value: "@query-param", Params: Params{{Key: "name", Value: "bar"}}},
				{Value: "@query-param", Params: Params{{Key: "name", Value: "var"}}},
			},
		},
	}
	base, err := Base(msg, sig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(base, `"@query-param";name="bar": with%20plus%20whitespace`) {
		t.Fatalf("unexpected bar encoding in signature base:\n%s", base)
	}
	if !strings.Contains(base, `"@query-param";name="var": this%20is%20a%20big%0Amultiline%20value`) {
		t.Fatalf("unexpected var encoding in signature base:\n%s", base)
	}
}
