// Package evm holds the embedded EVM token registry (SPEC §5.3) and address helpers.
package evm

import (
	"regexp"
	"strings"
)

// Token describes an ERC-20 asset accepted through the x402 "exact" scheme.
type Token struct {
	Preset        string
	Network       string // CAIP-2 identifier
	Asset         string // checksummed contract address
	EIP712Name    string
	EIP712Version string
	Decimals      int
	Testnet       bool
}

// Presets is the built-in registry. The EIP-712 domain name differs between Base
// mainnet ("USD Coin") and Base Sepolia ("USDC"); using the wrong one makes every
// signature invalid.
var Presets = map[string]Token{
	"base-mainnet-usdc": {
		Preset:        "base-mainnet-usdc",
		Network:       "eip155:8453",
		Asset:         "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
		EIP712Name:    "USD Coin",
		EIP712Version: "2",
		Decimals:      6,
	},
	"base-sepolia-usdc": {
		Preset:        "base-sepolia-usdc",
		Network:       "eip155:84532",
		Asset:         "0x036CbD53842c5426634e7929541eC2318f3dCF7e",
		EIP712Name:    "USDC",
		EIP712Version: "2",
		Decimals:      6,
		Testnet:       true,
	},
}

var (
	addrRe    = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	networkRe = regexp.MustCompile(`^eip155:[0-9]+$`)
)

// IsAddress reports whether s is a 20-byte hex address.
func IsAddress(s string) bool { return addrRe.MatchString(s) }

// IsEIP155Network reports whether s is a CAIP-2 eip155 network id.
func IsEIP155Network(s string) bool { return networkRe.MatchString(s) }

// knownPlaceholders are addresses copied from documentation and examples. Funds sent
// there are lost, so `agentgate validate` refuses them outside dry_run.
var knownPlaceholders = map[string]bool{
	"0x0000000000000000000000000000000000000000": true,
	"0x000000000000000000000000000000000000dead": true,
	"0xdeaddeaddeaddeaddeaddeaddeaddeaddeaddead": true,
	"0x1234567890123456789012345678901234567890": true,
	"0x1111111111111111111111111111111111111111": true,
	"0xffffffffffffffffffffffffffffffffffffffff": true,
	// Common example recipients in x402 documentation and SDK READMEs.
	"0x209693bc6afc0c5328ba36faf03c514ef312287c": true,
	"0x742d35cc6634c0532925a3b844bc454e4438f44e": true,
	"0xabcdef0123456789abcdef0123456789abcdef01": true,
}

// IsPlaceholderAddress reports whether addr is a well-known zero, burn or example
// address that must never be used as a real pay_to.
func IsPlaceholderAddress(addr string) bool {
	a := strings.ToLower(addr)
	if knownPlaceholders[a] {
		return true
	}
	body := strings.TrimPrefix(a, "0x")
	if strings.Trim(body, "0") == "" || strings.HasSuffix(body, "dead") && strings.Trim(strings.TrimSuffix(body, "dead"), "0") == "" {
		return true
	}
	// Token contracts are not valid recipients either.
	for _, t := range Presets {
		if strings.EqualFold(t.Asset, addr) {
			return true
		}
	}
	return false
}

// v1Networks maps CAIP-2 ids to the legacy x402 v1 network names
// (testdata/specs/upstream x402-specification-v1.md:549-550).
var v1Networks = map[string]string{
	"eip155:8453":  "base",
	"eip155:84532": "base-sepolia",
}

// V1NetworkName returns the x402 v1 network name for a CAIP-2 id, or "" when v1 has no
// name for that network (v1 payments are then not offered).
func V1NetworkName(caip2 string) string { return v1Networks[caip2] }
