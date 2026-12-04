package httpsig

import (
	"bufio"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Test vectors are read from the frozen RFC and draft texts at the line ranges
// documented in testdata/specs/digests/webbotauth-rfc9421.md §3.

func upstream(t *testing.T, rel string) []string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "testdata", "specs", "upstream", rel))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(b), "\n")
}

// extract returns lines from..to (1-based, inclusive), with indent stripped and
// RFC 8792 single-backslash wrapping undone.
func extract(t *testing.T, src []string, from, to, indent int) []string {
	t.Helper()
	var out []string
	cont := false
	for _, l := range src[from-1 : to] {
		if len(l) >= indent && strings.TrimSpace(l[:indent]) == "" {
			l = l[indent:]
		}
		if cont {
			l = strings.TrimLeft(l, " \t")
			out[len(out)-1] += l
		} else {
			out = append(out, l)
		}
		cont = strings.HasSuffix(out[len(out)-1], `\`)
		if cont {
			out[len(out)-1] = strings.TrimSuffix(out[len(out)-1], `\`)
		}
	}
	return out
}

func pemKey(t *testing.T, lines []string) crypto.PublicKey {
	t.Helper()
	blk, _ := pem.Decode([]byte(strings.Join(lines, "\n") + "\n"))
	if blk == nil {
		t.Fatal("no PEM block")
	}
	switch blk.Type {
	case "RSA PUBLIC KEY":
		k, err := x509.ParsePKCS1PublicKey(blk.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return k
	default:
		k, err := x509.ParsePKIXPublicKey(blk.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
}

// message parses an HTTP/1.1 request text (request line, headers, blank, body).
func message(t *testing.T, lines []string, scheme string) Message {
	t.Helper()
	text := strings.Join(lines, "\r\n") + "\r\n"
	if !strings.Contains(text, "\r\n\r\n") {
		text += "\r\n"
	}
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(text)))
	if err != nil {
		t.Fatal(err)
	}
	return Message{Method: req.Method, Scheme: scheme, Authority: req.Host, RequestURI: req.RequestURI, Header: req.Header}
}

func headerFrom(lines ...[]string) http.Header {
	h := http.Header{}
	for _, ls := range lines {
		for _, l := range ls {
			k, v, ok := strings.Cut(l, ":")
			if ok {
				h.Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
	}
	return h
}

func checkVector(t *testing.T, m Message, sigHeader http.Header, label string, wantBase []string, alg string, key crypto.PublicKey) {
	t.Helper()
	for k, v := range sigHeader {
		m.Header[k] = v
	}
	sigs, err := ParseSignatures(m.Header)
	if err != nil {
		t.Fatal(err)
	}
	var sig *Signature
	for _, s := range sigs {
		if s.Label == label {
			sig = s
		}
	}
	if sig == nil {
		t.Fatalf("label %s not found", label)
	}
	base, err := Base(m, sig)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(wantBase, "\n"); wantBase != nil && base != want {
		t.Fatalf("signature base mismatch\n got: %q\nwant: %q", base, want)
	}
	if err := Verify(alg, key, base, sig.Value); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// A modified base must not verify.
	if err := Verify(alg, key, base+"x", sig.Value); err == nil {
		t.Fatal("tampered base verified")
	}
}

func TestRFC9421Vectors(t *testing.T) {
	r := upstream(t, "rfc/rfc9421.txt")
	rsaPSS := pemKey(t, extract(t, r, 4482, 4490, 3))
	ecc := pemKey(t, extract(t, r, 4564, 4567, 3))
	ed := pemKey(t, extract(t, r, 4592, 4594, 3))
	rsaV15 := pemKey(t, extract(t, r, 4402, 4409, 3))
	testRequest := extract(t, r, 4630, 4638, 3)
	cases := []struct {
		name       string
		label      string
		base, si   [2]int
		sg         [2]int
		alg        string
		key        crypto.PublicKey
		msg        []string
		withSigHdr bool
	}{
		{"B.2.1 minimal", "sig-b21", [2]int{4664, 4665}, [2]int{4672, 4673}, [2]int{4674, 4679}, AlgRSAPSSSHA512, rsaPSS, testRequest, false},
		{"B.2.2 selective", "sig-b22", [2]int{4708, 4715}, [2]int{4722, 4724}, [2]int{4725, 4730}, AlgRSAPSSSHA512, rsaPSS, testRequest, false},
		{"B.2.3 full", "sig-b23", [2]int{4750, 4761}, [2]int{4768, 4770}, [2]int{4771, 4776}, AlgRSAPSSSHA512, rsaPSS, testRequest, false},
		{"B.2.6 ed25519", "sig-b26", [2]int{4864, 4872}, [2]int{4879, 4881}, [2]int{4882, 4883}, AlgEd25519, ed, testRequest, false},
		{"B.4 transform", "transform", [2]int{5019, 5024}, [2]int{}, [2]int{}, AlgEd25519, ed, extract(t, r, 5007, 5015, 3), true},
		{"4.3 proxy rsa-v1_5", "proxy_sig", [2]int{2619, 2630}, [2]int{}, [2]int{}, AlgRSAv15SHA256, rsaV15, extract(t, r, 2653, 2677, 3), true},
		// §4.3 client signature over the client's own request (base derived, not printed).
		{"4.3 client ecdsa", "sig1", [2]int{}, [2]int{}, [2]int{}, AlgECDSAP256SHA256, ecc, extract(t, r, 2564, 2577, 3), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := message(t, c.msg, "https")
			hdr := http.Header{}
			if !c.withSigHdr {
				hdr = headerFrom(extract(t, r, c.si[0], c.si[1], 3), extract(t, r, c.sg[0], c.sg[1], 3))
			}
			var base []string
			if c.base[0] != 0 {
				base = extract(t, r, c.base[0], c.base[1], 3)
			}
			checkVector(t, m, hdr, c.label, base, c.alg, c.key)
		})
	}
}

func TestWebBotAuthVectors(t *testing.T) {
	r := upstream(t, "rfc/rfc9421.txt")
	p := upstream(t, "webbotauth/draft-meunier-webbotauth-httpsig-protocol-02.txt")
	rsaPSS := pemKey(t, extract(t, r, 4482, 4490, 3))
	ed := pemKey(t, extract(t, r, 4592, 4594, 3))
	testRequest := extract(t, r, 4630, 4638, 3)
	cases := []struct {
		name             string
		base, sa, si, sg [2]int
		alg              string
		key              crypto.PublicKey
		legacy           bool
	}{
		{"E.1.1 rsa-pss dictionary", [2]int{1881, 1889}, [2]int{1911, 1911}, [2]int{1912, 1918}, [2]int{1919, 1919}, AlgRSAPSSSHA512, rsaPSS, false},
		{"E.1.2 rsa-pss legacy", [2]int{1934, 1942}, [2]int{1967, 1967}, [2]int{1968, 1974}, [2]int{1975, 1975}, AlgRSAPSSSHA512, rsaPSS, true},
		{"E.2.1 ed25519 dictionary", [2]int{1993, 2001}, [2]int{2023, 2023}, [2]int{2024, 2030}, [2]int{2031, 2031}, AlgEd25519, ed, false},
		{"E.2.2 ed25519 legacy", [2]int{2045, 2053}, [2]int{2060, 2060}, [2]int{2061, 2067}, [2]int{2068, 2068}, AlgEd25519, ed, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := message(t, testRequest, "https")
			hdr := headerFrom(extract(t, p, c.sa[0], c.sa[1], 0), extract(t, p, c.si[0], c.si[1], 0), extract(t, p, c.sg[0], c.sg[1], 0))
			m.Header.Set("Signature-Agent", hdr.Get("Signature-Agent"))
			hdr.Del("Signature-Agent")
			checkVector(t, m, hdr, "sig2", extract(t, p, c.base[0], c.base[1], 0), c.alg, c.key)
		})
	}
}

func TestThumbprints(t *testing.T) {
	r := upstream(t, "rfc/rfc9421.txt")
	// RFC 7638 §3.1 example RSA key: "n" is wrapped over several lines.
	r7638 := strings.Join(strings.Fields(strings.Join(upstream(t, "rfc/rfc7638.txt")[181:188], "")), "")
	nStart := strings.Index(r7638, `"n":"`) + len(`"n":"`)
	n7638 := r7638[nStart : nStart+strings.IndexByte(r7638[nStart:], '"')]
	cases := map[string]struct {
		jwk  JWK
		want string
	}{
		"RFC 7638 RSA example":      {JWK{Kty: "RSA", E: "AQAB", N: n7638}, "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"},
		"RFC 8037 Ed25519 example":  {JWK{Kty: "OKP", Crv: "Ed25519", X: "11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}, "kPrK_qmxVWaYVA9wwBF6Iuo3vVzz7TxHCTwXBygrS4k"},
		"RFC 9421 test-key-ed25519": {JWK{Kty: "OKP", Crv: "Ed25519", X: "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"}, "poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U"},
	}
	for name, c := range cases {
		got, err := Thumbprint(c.jwk)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q (%v), want %q", name, got, err, c.want)
		}
	}
	// The RFC 9421 RSA-PSS JWK (lines 4525-4556) thumbprints to the keyid used in P02.
	j := strings.Join(extract(t, r, 4525, 4556, 3), "")
	var n, e string
	for _, f := range []string{`"n": "`, `"e": "`} {
		i := strings.Index(j, f)
		if i < 0 {
			t.Fatalf("%s not found", f)
		}
		v := j[i+len(f):]
		v = v[:strings.IndexByte(v, '"')]
		if f[1] == 'n' {
			n = v
		} else {
			e = v
		}
	}
	k, err := (JWK{Kty: "RSA", N: n, E: e}).Key()
	if err != nil {
		t.Fatal(err)
	}
	if k.Thumbprint != "oD0HwocPBSfpNy5W3bpJeyFGY_IQ_YpqxSjQ3Yd-CLA" {
		t.Fatalf("rsa-pss thumbprint %s", k.Thumbprint)
	}
}

func TestStructuredFieldRoundTrip(t *testing.T) {
	for _, s := range []string{
		`a=1, b=2;x=1;y=2, c=(a b c)`,
		`sig1=("@method" "@authority");created=1618884475;keyid="k";tag="web-bot-auth"`,
		`d=?1;p, e=:aGVsbG8=:, f=1.5, g=tok/x:y`,
	} {
		d, err := ParseDictionary(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		out, err := SerializeDictionary(d)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ReplaceAll(out, "d;p", "d=?1;p") != strings.ReplaceAll(s, "d=?1;p", "d=?1;p") && out != strings.Replace(s, "d=?1;p", "d;p", 1) {
			t.Fatalf("round trip\n in: %s\nout: %s", s, out)
		}
	}
	for _, bad := range []string{`a=`, `A=1`, `a=1,`, `a="unterminated`, `a=(1 2`, `a=1.2345`, `a=:!!:`} {
		if _, err := ParseDictionary(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
