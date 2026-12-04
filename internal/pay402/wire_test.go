package pay402

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/ronskii2/agentgate/internal/evm"
)

func TestDecodeRejectsMalformed(t *testing.T) {
	for name, h := range map[string]string{
		"not base64":   "%%%",
		"url base64":   base64.RawURLEncoding.EncodeToString([]byte(`{"x402Version":2}`)) + "_-",
		"no version":   base64.StdEncoding.EncodeToString([]byte(`{"payload":{}}`)),
		"v3":           base64.StdEncoding.EncodeToString([]byte(`{"x402Version":3,"payload":{}}`)),
		"no auth":      base64.StdEncoding.EncodeToString([]byte(`{"x402Version":2,"accepted":{"scheme":"exact","network":"eip155:84532"},"payload":{"signature":"0x1"}}`)),
		"bad nonce":    base64.StdEncoding.EncodeToString([]byte(`{"x402Version":2,"accepted":{"scheme":"exact","network":"eip155:84532"},"payload":{"signature":"0x1","authorization":{"from":"0x857b06519E91e3A54538791bDbb0E22373e36b66","to":"0x209693Bc6afc0C5328bA36FaF03C514EF312287C","value":"1","validAfter":"0","validBefore":"9","nonce":"0x12"}}}`)),
		"no signature": base64.StdEncoding.EncodeToString([]byte(`{"x402Version":1,"scheme":"exact","network":"base-sepolia","payload":{"authorization":{}}}`)),
	} {
		if _, err := DecodeHeader(h); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOfferShapes(t *testing.T) {
	tok := evm.Presets["base-mainnet-usdc"]
	o := BuildOffer(tok, "0x1111111111111111111111111111111111111111", "50000", 300, true, "https://x/api", "", "")
	if o.V2.Extra["name"] != "USD Coin" || o.V2.Extra["paymentFlow"] != "upfront" {
		t.Fatalf("extra %v", o.V2.Extra)
	}
	v1, ok := o.V1()
	if !ok || v1.Network != "base" || v1.MaxAmountRequired != "50000" || v1.Description == "" {
		t.Fatalf("v1 %+v", v1)
	}
	custom := evm.Token{Network: "eip155:10", Asset: "0x2222222222222222222222222222222222222222", EIP712Name: "T", EIP712Version: "1"}
	if _, ok := BuildOffer(custom, "0x1", "1", 300, false, "", "", "").V1(); ok {
		t.Fatal("networks without a v1 name must not be offered over v1")
	}
}

func TestUSDMicros(t *testing.T) {
	if AtomicToUSDMicros("50000", 6) != 50000 || AtomicToUSDMicros("1000000000000000000", 18) != 1000000 || AtomicToUSDMicros("5", 2) != 50000 {
		t.Fatal("conversion")
	}
}

func TestPayerLocksSerializeAndTimeout(t *testing.T) {
	l := newPayerLocks(1)
	rel, ok := l.acquire(context.Background(), "a", time.Second)
	if !ok {
		t.Fatal("first acquire")
	}
	if _, ok := l.acquire(context.Background(), "a", 50*time.Millisecond); ok {
		t.Fatal("second acquire must wait and time out")
	}
	if _, ok := l.acquire(context.Background(), "b", 50*time.Millisecond); !ok {
		t.Fatal("other payer blocked")
	}
	go func() { time.Sleep(30 * time.Millisecond); rel() }()
	rel2, ok := l.acquire(context.Background(), "a", time.Second)
	if !ok {
		t.Fatal("acquire after release")
	}
	rel2()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sems) != 1 { // "b" was never released in this test
		t.Fatalf("semaphores leak: %d", len(l.sems))
	}
}
