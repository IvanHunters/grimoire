package daemon

import (
	"sync"
	"time"
)

// listMemo is a short-TTL, single-flight cache of one ListSessions result.
//
// The sidebar polls several listing endpoints (session-folders, by-project,
// active) every couple of seconds, and each one calls the daemon's slow "list"
// op (it enumerates every background worker, ~300-500ms). Without coalescing,
// one poll cycle fires three near-simultaneous list ops; with it they share a
// single fetch, and repeat polls inside the TTL skip the daemon entirely. Live
// state in a sidebar tolerates being at most one TTL stale.
//
// Holding the mutex across fetch is deliberate: it is the single-flight. The
// first caller runs the fetch while the others block, then they all read the
// freshly cached value instead of launching their own daemon round-trips.
type listMemo struct {
	mu   sync.Mutex
	ttl  time.Duration
	at   time.Time
	val  []Record
	err  error
	done bool
}

// get returns the cached value when it is younger than ttl, otherwise runs
// fetch, caches its result (value AND error, so a down daemon is not hammered),
// and returns it. now is injected so the TTL is testable without sleeping.
//
// The returned slice is always a fresh copy of the cached one: callers compact
// and reorder it in place (listLiveByCwd's splitResumeChildren reuses the
// backing array via live[:0]), and sharing the cached backing array across the
// several listing endpoints a single poll fans out to would corrupt it.
func (m *listMemo) get(now time.Time, fetch func() ([]Record, error)) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.done || now.Sub(m.at) >= m.ttl {
		m.val, m.err = fetch()
		m.at = now
		m.done = true
	}
	return cloneRecords(m.val), m.err
}

func cloneRecords(in []Record) []Record {
	if in == nil {
		return nil
	}
	out := make([]Record, len(in))
	copy(out, in)
	return out
}

// sessionListMemo is the process-wide cache behind ListSessionsCached. One
// second coalesces the handful of listing endpoints a single sidebar poll
// fires, while staying fresh across the 2-3s gap between polls.
var sessionListMemo = &listMemo{ttl: time.Second}

// ListSessionsCached is ListSessions behind the short-TTL single-flight cache.
// Use it from hot, frequently-polled listing paths (session-folders, by-project)
// where a slightly stale live-state snapshot is fine; use ListSessions directly
// where the freshest possible answer is required (dispatch, kill, resume).
func (c *Client) ListSessionsCached() ([]Record, error) {
	return sessionListMemo.get(time.Now(), c.ListSessions)
}
