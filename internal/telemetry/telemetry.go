// Package telemetry records agent traffic into the local agent_events table
// (SPEC §4.11). Events are buffered and written in batches off the request path.
// No request bodies, query strings or credentials are ever recorded.
package telemetry

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
)

// Event is one agent_events row.
type Event struct {
	TS               int64
	AgentID          string
	AuthTier         string
	Protocol         string // "html_pass", "markdown", "llms", "mcp", "x402", "acp", "ucp", "api"
	Method           string
	Path             string // path only, never the query string
	StatusCode       int
	BytesSent        int64
	EstimatedTokens  int
	HTMLBytesSaved   int
	RevenueUSDMicros int64
	ShadowUSDMicros  int64
	ErrorCode        string
	LatencyUS        int64
}

// Recorder batches events into SQLite.
type Recorder struct {
	db  *store.DB
	log *zap.Logger
	ch  chan Event
	mu  sync.Mutex
	buf []Event
}

const bufferSize = 4096

// NewRecorder creates a recorder.
func NewRecorder(db *store.DB, log *zap.Logger) *Recorder {
	return &Recorder{db: db, log: log, ch: make(chan Event, bufferSize)}
}

// Record enqueues an event; it never blocks the request (events are dropped when the
// buffer is full).
func (r *Recorder) Record(e Event) {
	if e.TS == 0 {
		e.TS = time.Now().Unix()
	}
	if len(e.Path) > 512 {
		e.Path = e.Path[:512]
	}
	select {
	case r.ch <- e:
	default:
	}
}

// Run drains the queue until ctx ends and prunes rows older than retentionDays.
func (r *Recorder) Run(ctx context.Context, retentionDays int) {
	flush := time.NewTicker(time.Second)
	prune := time.NewTicker(time.Hour)
	defer flush.Stop()
	defer prune.Stop()
	r.prune(retentionDays)
	for {
		select {
		case <-ctx.Done():
			r.drain()
			r.Flush()
			return
		case e := <-r.ch:
			r.mu.Lock()
			r.buf = append(r.buf, e)
			n := len(r.buf)
			r.mu.Unlock()
			if n >= 256 {
				r.Flush()
			}
		case <-flush.C:
			r.Flush()
		case <-prune.C:
			r.prune(retentionDays)
		}
	}
}

func (r *Recorder) drain() {
	for {
		select {
		case e := <-r.ch:
			r.mu.Lock()
			r.buf = append(r.buf, e)
			r.mu.Unlock()
		default:
			return
		}
	}
}

// Flush writes buffered events.
func (r *Recorder) Flush() {
	r.mu.Lock()
	batch := r.buf
	r.buf = nil
	r.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	err := r.db.Tx(context.Background(), func(tx *store.Tx) error {
		st, err := tx.Prepare(`INSERT INTO agent_events(ts, agent_id, auth_tier, protocol, method, path, status_code, bytes_sent,
			estimated_tokens, html_bytes_saved, revenue_usd_micros, shadow_usd_micros, error_code, latency_us)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, e := range batch {
			var ec any
			if e.ErrorCode != "" {
				ec = e.ErrorCode
			}
			if _, err := st.Exec(e.TS, e.AgentID, e.AuthTier, e.Protocol, e.Method, e.Path, e.StatusCode, e.BytesSent,
				e.EstimatedTokens, e.HTMLBytesSaved, e.RevenueUSDMicros, e.ShadowUSDMicros, ec, e.LatencyUS); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && r.log != nil {
		r.log.Warn("telemetry flush failed", zap.Error(err), zap.Int("events", len(batch)))
	}
}

func (r *Recorder) prune(days int) {
	if days <= 0 {
		return
	}
	cut := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
	r.db.ExecContext(context.Background(), "DELETE FROM agent_events WHERE ts < ?", cut)
}
