package commerce

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"
)

// maxBody bounds commerce request bodies.
const maxBody = 1 << 20

func readBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, maxBody+1))
}

// capture records a response so that it can be stored for idempotent replays.
type capture struct {
	hdr    http.Header
	status int
	buf    bytes.Buffer
}

func newCapture() *capture { return &capture{hdr: http.Header{}} }

func (c *capture) Header() http.Header { return c.hdr }
func (c *capture) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}
func (c *capture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.buf.Write(p)
}

func (c *capture) flushTo(w http.ResponseWriter) {
	for k, v := range c.hdr {
		w.Header()[k] = v
	}
	if c.status == 0 {
		c.status = http.StatusOK
	}
	w.WriteHeader(c.status)
	_, _ = w.Write(c.buf.Bytes())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b = []byte(`{"type":"processing_error","code":"processing_error","message":"response encoding failed"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func rfc3339(unix int64) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}

func setRetryAfter(w http.ResponseWriter, secs int) {
	if secs > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
}

// detached returns a context that survives the client disconnecting: once a saga
// call has started it must run to the end of its current step.
func detached(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// present reports whether a JSON object field was present (even if null).
func present(m map[string]json.RawMessage, k string) bool { _, ok := m[k]; return ok }

// isNull reports whether a present field is JSON null.
func isNull(m map[string]json.RawMessage, k string) bool {
	v, ok := m[k]
	return ok && string(bytes.TrimSpace(v)) == "null"
}
