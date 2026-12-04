package evm

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func abiString(s string) string {
	b := make([]byte, 64+((len(s)+31)/32)*32)
	b[31] = 32
	b[63] = byte(len(s))
	copy(b[64:], s)
	return "0x" + hex.EncodeToString(b)
}

func fakeRPC(name, version string, decimals int, chain string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params []json.RawMessage
		}
		json.NewDecoder(r.Body).Decode(&req)
		res := ""
		switch req.Method {
		case "eth_chainId":
			res = chain
		case "eth_call":
			p := string(req.Params[0])
			switch {
			case strings.Contains(p, selName):
				res = abiString(name)
			case strings.Contains(p, selVersion):
				res = abiString(version)
			case strings.Contains(p, selDecimals):
				res = fmt.Sprintf("0x%064x", decimals)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
}

func TestCheckTokenSepolia(t *testing.T) {
	srv := fakeRPC("USDC", "2", 6, "0x14a34")
	defer srv.Close()
	res, err := CheckToken(context.Background(), srv.URL, Presets["base-sepolia-usdc"])
	if err != nil || len(res.Mismatches) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestCheckTokenDetectsMainnetNameOnTestnet(t *testing.T) {
	srv := fakeRPC("USDC", "2", 6, "0x14a34")
	defer srv.Close()
	tok := Presets["base-sepolia-usdc"]
	tok.EIP712Name = "USD Coin"
	res, err := CheckToken(context.Background(), srv.URL, tok)
	if err != nil || len(res.Mismatches) != 1 {
		t.Fatalf("expected one name mismatch: %v %+v", err, res)
	}
}

func TestPlaceholders(t *testing.T) {
	for _, a := range []string{"0x0000000000000000000000000000000000000000", "0x000000000000000000000000000000000000dEaD", "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"} {
		if !IsPlaceholderAddress(a) {
			t.Errorf("%s must be a placeholder", a)
		}
	}
	if IsPlaceholderAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed") {
		t.Error("real-looking address flagged")
	}
}
