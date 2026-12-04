package commerce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"sort"
	"strings"

	"github.com/ronskii2/agentgate/internal/store"
)

// Idempotency (SPEC §4.7; ACP RFC-CO:232-318 per SPEC_LOCK_NOTES A7; UCP
// signatures.md:828-848). Keys are scoped to protocol + actor + endpoint, a lease
// marks in-flight requests, 5xx responses are never stored and records expire after
// IdemTTL (deleted by pii_scrubber because cached bodies may carry buyer data).
const (
	IdemTTL   = 24 * 3600
	IdemLease = 120
)

// IdemResponse is a stored response.
type IdemResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"-"`
}

// errIdemInFlight / errIdemConflict are returned by idemBegin.
var (
	errIdemInFlight = errors.New("idempotency key in flight")
	errIdemConflict = errors.New("idempotency key reused with a different request")
)

// SemanticHash hashes a JSON body by semantic equality (ACP RFC-CO:253-262): key
// order is irrelevant, 1.0 equals 1, null differs from absent, array order matters.
func SemanticHash(body []byte) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return RawHash(body)
	}
	var b strings.Builder
	canon(&b, v)
	sum := sha256.Sum256([]byte(b.String()))
	return "sem:" + hex.EncodeToString(sum[:])
}

// RawHash hashes the raw body bytes (UCP).
func RawHash(body []byte) string {
	sum := sha256.Sum256(body)
	return "raw:" + hex.EncodeToString(sum[:])
}

func canon(b *strings.Builder, v any) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			canon(b, x[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			canon(b, e)
		}
		b.WriteByte(']')
	case json.Number:
		f, _, err := big.ParseFloat(x.String(), 10, 256, big.ToNearestEven)
		if err != nil {
			b.WriteString(x.String())
			return
		}
		b.WriteString(f.Text('g', 40))
	default:
		vb, _ := json.Marshal(x)
		b.Write(vb)
	}
}

// idemBegin claims (scope, key). It returns a stored response to replay, or claims
// the key for the caller (returning a unique lease token) who must then call
// idemFinish or idemAbort with that token.
func idemBegin(ctx context.Context, db *store.DB, scope, key, endpoint, hash string) (*IdemResponse, string, error) {
	now := store.Now()
	var replay *IdemResponse
	token := newID("lt_")
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		var h string
		var status sql.NullInt64
		var hdrs, body sql.NullString
		var lease, expires int64
		err := tx.QueryRowContext(ctx, `SELECT request_hash, status_code, response_headers, response_body, lease_expires_at, expires_at
			FROM idempotency_keys WHERE scope = ? AND idem_key = ?`, scope, key).Scan(&h, &status, &hdrs, &body, &lease, &expires)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case expires < now || (!status.Valid && lease < now):
			// Expired record or a crashed in-flight request: a new request.
			if _, err := tx.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE scope = ? AND idem_key = ?`, scope, key); err != nil {
				return err
			}
		case h != hash:
			return errIdemConflict
		case !status.Valid:
			return errIdemInFlight
		default:
			replay = &IdemResponse{Status: int(status.Int64), Body: []byte(body.String)}
			_ = json.Unmarshal([]byte(hdrs.String), &replay.Headers)
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys (scope, idem_key, endpoint, request_hash, lease_expires_at, created_at, expires_at, lease_token)
			VALUES (?,?,?,?,?,?,?,?)`, scope, key, endpoint, hash, now+IdemLease, now, now+IdemTTL, token)
		return err
	})
	if replay != nil || err != nil {
		return replay, "", err
	}
	return nil, token, nil
}

// isTransientIdem reports whether a response is retryable / non-terminal and must
// NOT be cached for 24h under an Idempotency-Key.
func isTransientIdem(r IdemResponse) bool {
	if r.Status >= 500 || r.Status == http.StatusConflict || r.Status == http.StatusTooManyRequests {
		return true
	}
	if r.Headers["Retry-After"] != "" {
		return true
	}
	if bytes.Contains(r.Body, []byte(`"complete_in_progress"`)) {
		return true
	}
	if r.Status == http.StatusOK && bytes.Contains(r.Body, []byte(`"code":"conflict"`)) {
		return true
	}
	return false
}

// idemFinish stores the response (never transient/retryable responses: the key is
// released instead), guarded by leaseToken so a slow expired request cannot
// overwrite a newer one.
func idemFinish(ctx context.Context, db *store.DB, scope, key, leaseToken string, r IdemResponse) {
	if isTransientIdem(r) {
		idemAbort(ctx, db, scope, key, leaseToken)
		return
	}
	_, _ = db.ExecContext(ctx, `UPDATE idempotency_keys SET status_code = ?, response_headers = ?, response_body = ?
		WHERE scope = ? AND idem_key = ? AND lease_token = ? AND status_code IS NULL`,
		r.Status, mustJSON(r.Headers), string(r.Body), scope, key, leaseToken)
}

// idemAbort releases a claimed key owned by leaseToken.
func idemAbort(ctx context.Context, db *store.DB, scope, key, leaseToken string) {
	_, _ = db.ExecContext(context.WithoutCancel(ctx), `DELETE FROM idempotency_keys WHERE scope = ? AND idem_key = ? AND lease_token = ? AND status_code IS NULL`,
		scope, key, leaseToken)
}
