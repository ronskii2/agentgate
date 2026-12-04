package gateway

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// SPEC §5.6: system workers run immediately at start, then every interval.
func TestEveryRunsImmediatelyThenPeriodically(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n atomic.Int32
	first := make(chan time.Time, 1)
	start := time.Now()
	go every(ctx, 40*time.Millisecond, 0, func() {
		if n.Add(1) == 1 {
			first <- time.Now()
		}
	})
	select {
	case at := <-first:
		if at.Sub(start) > 20*time.Millisecond {
			t.Fatalf("first run after %v, want immediate", at.Sub(start))
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not run at start")
	}
	time.Sleep(150 * time.Millisecond)
	if got := n.Load(); got < 3 || got > 5 {
		t.Fatalf("runs in ~150ms at 40ms interval: %d", got)
	}
	cancel()
	time.Sleep(60 * time.Millisecond)
	after := n.Load()
	time.Sleep(100 * time.Millisecond)
	if n.Load() != after {
		t.Fatal("worker kept running after shutdown")
	}
	if WorkerInterval != 60*time.Second {
		t.Fatalf("WorkerInterval = %v, SPEC §5.6 requires 60s", WorkerInterval)
	}
}
