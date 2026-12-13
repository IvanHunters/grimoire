package scheduler

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestScheduler_ClaimIsAtomic pins the fix for the run-twice race: tick and
// RunNow used to Load-then-Store on the running map, so two callers could both
// observe "not running" before either stored, and start the same task twice
// (two claude processes, double token spend, duplicate comments). claim must
// grant exactly one winner even under heavy contention.
func TestScheduler_ClaimIsAtomic(t *testing.T) {
	s := &Scheduler{}
	const n = 200
	var wins int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if s.claim("task-1") {
				atomic.AddInt64(&wins, 1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if wins != 1 {
		t.Fatalf("claim granted to %d goroutines, want exactly 1", wins)
	}

	// A different task must be claimable independently.
	if !s.claim("task-2") {
		t.Fatal("claim of a fresh task id should succeed")
	}

	// After release the same id must be claimable again.
	s.release("task-1")
	if !s.claim("task-1") {
		t.Fatal("claim after release should succeed")
	}
}
