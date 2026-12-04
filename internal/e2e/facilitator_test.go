package e2e

import (
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	evmmech "github.com/x402-foundation/x402/go/v2/mechanisms/evm"
)

// MockFacilitator implements the x402 facilitator HTTP API (/verify, /settle) with an
// in-memory USDC ledger. It checks the EIP-712 TransferWithAuthorization signature
// with the hashing code of the official x402 Go module, the recipient, the exact
// amount, the validity window, nonce reuse and the payer's balance — the checks of
// the Go reference facilitator (digest x402.md §3.4) without a chain.
type MockFacilitator struct {
	*httptest.Server
	mu         sync.Mutex
	Balances   map[string]*big.Int // lowercase address -> atomic units
	usedNonces map[string]bool
	// SettleMode: "ok" (default), "fail", "pending", "down".
	SettleMode  string
	SettleDelay time.Duration
	Verifies    atomic.Int64
	Settles     atomic.Int64
	Bodies      []string
	txCounter   int
}

// NewMockFacilitator starts the mock.
func NewMockFacilitator(t *testing.T) *MockFacilitator {
	f := &MockFacilitator{Balances: map[string]*big.Int{}, usedNonces: map[string]bool{}, SettleMode: "ok"}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// Fund sets the balance of addr.
func (f *MockFacilitator) Fund(addr string, amount int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Balances[strings.ToLower(addr)] = big.NewInt(amount)
}

// Balance returns the balance of addr.
func (f *MockFacilitator) Balance(addr string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.Balances[strings.ToLower(addr)]; b != nil {
		return b.Int64()
	}
	return 0
}

// SetMode changes the settle behavior.
func (f *MockFacilitator) SetMode(m string) {
	f.mu.Lock()
	f.SettleMode = m
	f.mu.Unlock()
}

type facReq struct {
	X402Version         int             `json:"x402Version"`
	PaymentPayload      json.RawMessage `json:"paymentPayload"`
	PaymentRequirements json.RawMessage `json:"paymentRequirements"`
}

func (f *MockFacilitator) serve(w http.ResponseWriter, r *http.Request) {
	var req facReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	f.mu.Lock()
	f.Bodies = append(f.Bodies, string(req.PaymentPayload))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/verify":
		f.Verifies.Add(1)
		f.mu.Lock()
		payer, reason := f.check(req)
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"isValid": reason == "", "invalidReason": reason, "payer": payer})
	case "/settle":
		f.Settles.Add(1)
		if f.SettleDelay > 0 {
			time.Sleep(f.SettleDelay)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		network := networkOf(req)
		payer, reason := f.check(req)
		mode := f.SettleMode
		if mode == "down" {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"unavailable"}`)
			return
		}
		if reason != "" {
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errorReason": reason, "payer": payer, "transaction": "", "network": network})
			return
		}
		f.txCounter++
		tx := fmt.Sprintf("0x%064x", f.txCounter)
		switch mode {
		case "fail":
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errorReason": "invalid_exact_evm_transaction_failed", "payer": payer, "transaction": "", "network": network})
		case "pending":
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errorReason": "settlement_pending", "payer": payer, "transaction": tx, "network": network})
		default:
			auth := authOf(req)
			v, _ := new(big.Int).SetString(auth.Value, 10)
			f.Balances[payer].Sub(f.Balances[payer], v)
			f.usedNonces[strings.ToLower(auth.Nonce)] = true
			json.NewEncoder(w).Encode(map[string]any{"success": true, "payer": payer, "transaction": tx, "network": network, "amount": auth.Value})
		}
	default:
		http.NotFound(w, r)
	}
}

type mockAuth struct {
	From, To, Value, ValidAfter, ValidBefore, Nonce string
}

func authOf(req facReq) mockAuth {
	var p struct {
		Payload struct {
			Signature     string   `json:"signature"`
			Authorization mockAuth `json:"authorization"`
		} `json:"payload"`
	}
	json.Unmarshal(req.PaymentPayload, &p)
	return p.Payload.Authorization
}

func networkOf(req facReq) string {
	var p struct {
		Network  string `json:"network"`
		Accepted struct {
			Network string `json:"network"`
		} `json:"accepted"`
	}
	json.Unmarshal(req.PaymentPayload, &p)
	if p.Accepted.Network != "" {
		return p.Accepted.Network
	}
	return map[string]string{"base-sepolia": "eip155:84532", "base": "eip155:8453"}[p.Network]
}

// check returns the payer and an invalid reason ("" when valid). Caller holds mu.
func (f *MockFacilitator) check(req facReq) (string, string) {
	var p struct {
		Payload struct {
			Signature     string   `json:"signature"`
			Authorization mockAuth `json:"authorization"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(req.PaymentPayload, &p); err != nil {
		return "", "invalid_payload"
	}
	var rq map[string]any
	json.Unmarshal(req.PaymentRequirements, &rq)
	a := p.Payload.Authorization
	payer := strings.ToLower(a.From)
	amount, _ := rq["amount"].(string)
	if amount == "" {
		amount, _ = rq["maxAmountRequired"].(string)
	}
	extra, _ := rq["extra"].(map[string]any)
	name, _ := extra["name"].(string)
	version, _ := extra["version"].(string)
	asset, _ := rq["asset"].(string)
	payTo, _ := rq["payTo"].(string)
	network := networkOf(req)
	chain := map[string]int64{"eip155:84532": 84532, "eip155:8453": 8453}[network]
	if chain == 0 {
		return payer, "invalid_network"
	}
	va, _ := new(big.Int).SetString(a.ValidAfter, 10)
	vb, _ := new(big.Int).SetString(a.ValidBefore, 10)
	val, _ := new(big.Int).SetString(a.Value, 10)
	nonce, err := hex.DecodeString(strings.TrimPrefix(a.Nonce, "0x"))
	if va == nil || vb == nil || val == nil || err != nil || len(nonce) != 32 {
		return payer, "invalid_exact_evm_payload"
	}
	hash, err := evmmech.HashEIP3009Authorization(evmmech.ExactEIP3009Authorization{
		From: a.From, To: a.To, Value: a.Value, ValidAfter: a.ValidAfter, ValidBefore: a.ValidBefore, Nonce: a.Nonce,
	}, big.NewInt(chain), asset, name, version)
	if err != nil {
		return payer, "invalid_exact_evm_payload"
	}
	sig, err := hex.DecodeString(strings.TrimPrefix(p.Payload.Signature, "0x"))
	if err != nil || len(sig) != 65 {
		return payer, "invalid_exact_evm_signature"
	}
	if sig[64] >= 27 {
		sig[64] -= 27
	}
	pub, err := crypto.SigToPub(hash, sig)
	if err != nil || !strings.EqualFold(crypto.PubkeyToAddress(*pub).Hex(), a.From) {
		return payer, "invalid_exact_evm_signature"
	}
	switch {
	case !strings.EqualFold(a.To, payTo):
		return payer, "invalid_exact_evm_payload_recipient_mismatch"
	case a.Value != amount:
		return payer, "invalid_exact_evm_payload_authorization_value_mismatch"
	case vb.Int64() < time.Now().Unix()+6:
		return payer, "invalid_exact_evm_payload_authorization_valid_before"
	case va.Int64() > time.Now().Unix():
		return payer, "invalid_exact_evm_payload_authorization_valid_after"
	case f.usedNonces[strings.ToLower(a.Nonce)]:
		return payer, "invalid_exact_evm_nonce_already_used"
	}
	bal := f.Balances[payer]
	if bal == nil || bal.Cmp(val) < 0 {
		return payer, "invalid_exact_evm_insufficient_balance"
	}
	return payer, ""
}

// Wallet is a test buyer key.
type Wallet struct {
	Key     *ecdsa.PrivateKey
	Hex     string
	Address string
}

// NewWallet generates a buyer wallet.
func NewWallet(t *testing.T) Wallet {
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return Wallet{Key: k, Hex: hex.EncodeToString(crypto.FromECDSA(k)), Address: crypto.PubkeyToAddress(k.PublicKey).Hex()}
}
