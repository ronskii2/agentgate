package evm

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
)

// Function selectors (first 4 bytes of keccak256 of the signature).
const (
	selName     = "0x06fdde03" // name()
	selVersion  = "0x54fd4d50" // version()
	selDecimals = "0x313ce567" // decimals()
)

// TokenCheck is the result of CheckToken.
type TokenCheck struct {
	ChainID    uint64
	Name       string
	Version    string
	Decimals   int
	Mismatches []string
}

// CheckToken reads name(), version() and decimals() of tok.Asset over JSON-RPC and
// compares them, and the chain id, with the registry values (`agentgate validate
// --online`, SPEC §5.3).
func CheckToken(ctx context.Context, rpcURL string, tok Token) (*TokenCheck, error) {
	c := &rpcClient{url: rpcURL}
	res := &TokenCheck{}
	var chainHex string
	if err := c.call(ctx, "eth_chainId", []any{}, &chainHex); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(chainHex, "0x"), 16, 64)
	if err != nil {
		return nil, fmt.Errorf("eth_chainId: %w", err)
	}
	res.ChainID = id
	if want := "eip155:" + strconv.FormatUint(id, 10); want != tok.Network {
		res.Mismatches = append(res.Mismatches, fmt.Sprintf("RPC chain is %s but the config uses %s", want, tok.Network))
	}
	call := func(sel string) ([]byte, error) {
		var out string
		err := c.call(ctx, "eth_call", []any{map[string]string{"to": tok.Asset, "data": sel}, "latest"}, &out)
		if err != nil {
			return nil, err
		}
		return hex.DecodeString(strings.TrimPrefix(out, "0x"))
	}
	if b, err := call(selName); err != nil {
		return nil, fmt.Errorf("name(): %w", err)
	} else if res.Name, err = decodeString(b); err != nil {
		return nil, fmt.Errorf("name(): %w", err)
	}
	if b, err := call(selVersion); err != nil {
		res.Mismatches = append(res.Mismatches, "version() is not implemented by the contract (EIP-712 domain version unknown)")
	} else if res.Version, err = decodeString(b); err != nil {
		return nil, fmt.Errorf("version(): %w", err)
	}
	if b, err := call(selDecimals); err != nil {
		return nil, fmt.Errorf("decimals(): %w", err)
	} else if len(b) < 32 {
		return nil, fmt.Errorf("decimals(): short result")
	} else {
		res.Decimals = int(new(big.Int).SetBytes(b[:32]).Int64())
	}
	if res.Name != tok.EIP712Name {
		res.Mismatches = append(res.Mismatches, fmt.Sprintf("name() is %q but eip712_name is %q", res.Name, tok.EIP712Name))
	}
	if res.Version != "" && res.Version != tok.EIP712Version {
		res.Mismatches = append(res.Mismatches, fmt.Sprintf("version() is %q but eip712_version is %q", res.Version, tok.EIP712Version))
	}
	if res.Decimals != tok.Decimals {
		res.Mismatches = append(res.Mismatches, fmt.Sprintf("decimals() is %d but the config uses %d", res.Decimals, tok.Decimals))
	}
	return res, nil
}

// decodeString decodes an ABI-encoded dynamic string return value.
func decodeString(b []byte) (string, error) {
	if len(b) < 64 {
		return "", fmt.Errorf("short ABI string (%d bytes)", len(b))
	}
	off := new(big.Int).SetBytes(b[:32])
	if !off.IsInt64() || off.Int64()+32 > int64(len(b)) {
		return "", fmt.Errorf("bad ABI offset")
	}
	o := int(off.Int64())
	n := new(big.Int).SetBytes(b[o : o+32])
	if !n.IsInt64() || int64(o+32)+n.Int64() > int64(len(b)) {
		return "", fmt.Errorf("bad ABI length")
	}
	return string(b[o+32 : o+32+int(n.Int64())]), nil
}

type rpcClient struct{ url string }

func (c *rpcClient) call(ctx context.Context, method string, params []any, out any) error {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("%s: HTTP %d: %w", method, resp.StatusCode, err)
	}
	if r.Error != nil {
		return fmt.Errorf("%s: %s (%d)", method, r.Error.Message, r.Error.Code)
	}
	return json.Unmarshal(r.Result, out)
}
