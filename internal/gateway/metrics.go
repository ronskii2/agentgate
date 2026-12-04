package gateway

import (
	"context"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/prometheus/client_golang/prometheus"
)

// registerMetrics exposes AgentGate metrics on the Caddy metrics registry, served on
// global.metrics_listen. Values are read from the per-site databases so they survive
// restarts and config reloads.
func registerMetrics(ctx caddy.Context, a *App) error {
	reg := ctx.GetMetricsRegistry()
	if reg == nil {
		return nil
	}
	for id, s := range a.sites {
		db := s.DB
		labels := prometheus.Labels{"site": id}
		collectors := []prometheus.Collector{
			prometheus.NewCounterFunc(prometheus.CounterOpts{
				Name:        "agentgate_x402_refunds_due_total",
				Help:        "x402 payments moved to the refund ledger (refund_due) since the database was created.",
				ConstLabels: labels,
			}, func() float64 { return countRows(db.QueryRowContext, `SELECT count(*) FROM refund_ledger`) }),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name:        "agentgate_x402_refunds_open",
				Help:        "Refund ledger entries still in status refund_due.",
				ConstLabels: labels,
			}, func() float64 {
				return countRows(db.QueryRowContext, `SELECT count(*) FROM refund_ledger WHERE status = 'refund_due'`)
			}),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name:        "agentgate_failed_fulfillments_open",
				Help:        "Unresolved payment/order reconciliation incidents.",
				ConstLabels: labels,
			}, func() float64 {
				return countRows(db.QueryRowContext, `SELECT count(*) FROM failed_fulfillments WHERE resolved = 0`)
			}),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name:        "agentgate_content_pages_indexed",
				Help:        "Pages with render_status ok.",
				ConstLabels: labels,
			}, func() float64 {
				return countRows(db.QueryRowContext, `SELECT count(*) FROM resources WHERE render_status = 'ok'`)
			}),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name:        "agentgate_webhook_outbox_dead_letters",
				Help:        "Order webhooks that exhausted their retries.",
				ConstLabels: labels,
			}, func() float64 {
				return countRows(db.QueryRowContext, `SELECT count(*) FROM webhook_outbox WHERE status = 'dead_letter'`)
			}),
		}
		for _, c := range collectors {
			if err := reg.Register(c); err != nil {
				if _, dup := err.(prometheus.AlreadyRegisteredError); !dup {
					return err
				}
			}
		}
	}
	return nil
}

type rowQuerier interface{ Scan(dest ...any) error }

func countRows[R rowQuerier](q func(ctx context.Context, query string, args ...any) R, query string) float64 {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var n int64
	if err := q(ctx, query).Scan(&n); err != nil {
		return 0
	}
	return float64(n)
}
