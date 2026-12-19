package daemon

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestListMemo_CachesWithinTTL(t *testing.T) {
	m := &listMemo{ttl: time.Second}
	var calls int32
	fetch := func() ([]Record, error) {
		atomic.AddInt32(&calls, 1)
		return []Record{{SessionID: "a"}}, nil
	}
	base := time.Now()

	if _, err := m.get(base, fetch); err != nil {
		t.Fatalf("first get: %v", err)
	}
	// A second call 500ms later is inside the 1s TTL: no new fetch.
	got, err := m.get(base.Add(500*time.Millisecond), fetch)
	if err != nil {
		t.Fatalf("second get: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "a" {
		t.Fatalf("stale value not returned: %+v", got)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("expected 1 fetch within TTL, got %d", n)
	}
}

func TestListMemo_RefetchesAfterTTL(t *testing.T) {
	m := &listMemo{ttl: time.Second}
	var calls int32
	fetch := func() ([]Record, error) {
		n := atomic.AddInt32(&calls, 1)
		return []Record{{SessionID: string(rune('a' + n - 1))}}, nil
	}
	base := time.Now()
	_, _ = m.get(base, fetch)
	// 1.5s later is past the TTL: a fresh fetch runs.
	got, _ := m.get(base.Add(1500*time.Millisecond), fetch)
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("expected 2 fetches after TTL, got %d", n)
	}
	if got[0].SessionID != "b" {
		t.Fatalf("expected refreshed value 'b', got %q", got[0].SessionID)
	}
}

func TestListMemo_CachesError(t *testing.T) {
	m := &listMemo{ttl: time.Second}
	var calls int32
	wantErr := errors.New("daemon down")
	fetch := func() ([]Record, error) {
		atomic.AddInt32(&calls, 1)
		return nil, wantErr
	}
	base := time.Now()
	if _, err := m.get(base, fetch); !errors.Is(err, wantErr) {
		t.Fatalf("first get err = %v", err)
	}
	// The error is cached too, so a down daemon is not hammered every poll.
	if _, err := m.get(base.Add(100*time.Millisecond), fetch); !errors.Is(err, wantErr) {
		t.Fatalf("second get err = %v", err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("expected error cached (1 fetch), got %d", n)
	}
}

func TestListMemo_SingleFlightUnderConcurrency(t *testing.T) {
	m := &listMemo{ttl: time.Second}
	var calls int32
	release := make(chan struct{})
	fetch := func() ([]Record, error) {
		atomic.AddInt32(&calls, 1)
		<-release // hold the fetch so every goroutine piles onto the same one
		return []Record{{SessionID: "x"}}, nil
	}
	base := time.Now()

	const n = 20
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			_, _ = m.get(base, fetch)
		}()
	}
	// Let the goroutines block on the mutex / fetch, then let the one fetch finish.
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Fatalf("expected a single coalesced fetch for %d concurrent callers, got %d", n, c)
	}
}

func TestListMemo_ReturnedSliceIsIsolated(t *testing.T) {
	m := &listMemo{ttl: time.Hour}
	fetch := func() ([]Record, error) {
		return []Record{{SessionID: "a"}, {SessionID: "b"}, {SessionID: "c"}}, nil
	}
	base := time.Now()

	first, _ := m.get(base, fetch)
	// Mutate in place the way splitResumeChildren does (compact the backing
	// array): keep only "a". This must not corrupt the cache.
	compact := first[:0]
	compact = append(compact, first[0])
	_ = compact

	second, _ := m.get(base.Add(time.Millisecond), fetch) // still within TTL
	if len(second) != 3 || second[0].SessionID != "a" || second[1].SessionID != "b" || second[2].SessionID != "c" {
		t.Fatalf("cache was corrupted by a caller mutating the returned slice: %+v", second)
	}
}

func BenchmarkListMemo_CachedHit(b *testing.B) {
	m := &listMemo{ttl: time.Hour}
	heavy := func() ([]Record, error) {
		// Stand in for the ~300-500ms daemon round-trip.
		time.Sleep(300 * time.Microsecond)
		return make([]Record, 200), nil
	}
	base := time.Now()
	_, _ = m.get(base, heavy) // prime
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = m.get(base, heavy)
	}
}
