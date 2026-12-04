// Package memory returns memory freed by bulk jobs to the operating system.
package memory

import (
	"runtime/debug"
	"sync"
	"time"
)

// releaseDelay coalesces bursts of bulk jobs (several sites syncing at once).
const releaseDelay = 2 * time.Second

var (
	releaseMu    sync.Mutex
	releaseTimer *time.Timer
)

// Release returns heap memory freed by a bulk job (a content or catalog sync)
// to the operating system shortly after the last such job ends. The Go runtime keeps
// freed pages for reuse and its background scavenger returns them slowly, so after
// indexing thousands of pages or offers the idle RSS would stay far above the live
// heap (SPEC §8.1 memory budget). The cost is one forced collection per sync burst.
func Release() {
	releaseMu.Lock()
	defer releaseMu.Unlock()
	if releaseTimer == nil {
		releaseTimer = time.AfterFunc(releaseDelay, debug.FreeOSMemory)
		return
	}
	releaseTimer.Reset(releaseDelay)
}
