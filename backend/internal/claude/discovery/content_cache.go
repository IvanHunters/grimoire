package discovery

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
)

// ContentCache keeps every transcript's pre-extracted searchable prose in
// memory so a search scans hundreds of MB of RAM instead of re-reading
// gigabytes of JSONL from disk. It is a performance layer only: a search
// that finds an entry whose {mtime,size} no longer matches the live file
// (or no entry at all) reads the source directly, so results are never
// served stale. Reconcile keeps the in-memory set in step with disk and
// is cheap to call repeatedly from a background loop.
type ContentCache struct {
	cacheDir string
	mu       sync.RWMutex
	entries  map[string]*cacheEntry // keyed by source path
}

// NewContentCache returns an empty cache backed by cacheDir for its
// persisted blobs. Call Reconcile (e.g. in a background goroutine) to
// populate it; until then Search transparently falls back to reading
// sources directly.
func NewContentCache(cacheDir string) *ContentCache {
	return &ContentCache{cacheDir: cacheDir, entries: map[string]*cacheEntry{}}
}

// Reconcile brings the in-memory cache in step with the transcripts on
// disk: unchanged files are kept as-is (no disk read), new or changed
// files are re-extracted through the persistent cache, and entries whose
// source has disappeared are dropped. Extraction runs concurrently.
// Returns how many entries had to be (re)built from a source, which the
// background loop logs and tests assert. Safe to call repeatedly.
func (c *ContentCache) Reconcile(ctx context.Context) (built int, err error) {
	root, err := ProjectsRoot()
	if err != nil {
		return 0, err
	}
	targets, err := gatherTargets(root, "")
	if err != nil {
		return 0, err
	}

	// Snapshot the current entries so the reconcile reads without holding
	// the lock; the map is swapped in at the end.
	c.mu.RLock()
	prev := c.entries
	c.mu.RUnlock()

	type outcome struct {
		entry *cacheEntry
		built bool
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > 12 {
		workers = 12
	}
	if workers > len(targets) {
		workers = len(targets)
	}
	if workers < 1 {
		workers = 1
	}

	jobs := make(chan searchTarget)
	var mu sync.Mutex
	next := make(map[string]*cacheEntry, len(targets))
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if ctx.Err() != nil {
					return
				}
				var oc outcome
				if e := prev[t.path]; e != nil && e.MtimeNano == t.mtimeNano && e.SizeBytes == t.sizeBytes {
					// Unchanged since last reconcile: reuse the extracted
					// Units (immutable after extraction) but publish a NEW
					// entry with the current metadata label. Mutating the
					// previously-published entry in place would race a
					// concurrent Search still reading it under RLock.
					cp := *e
					cp.SessionID = t.sessionID
					cp.SanitizedDir = t.sanitizedDir
					cp.State = t.state
					oc = outcome{entry: &cp, built: false}
				} else if e, rerr := reconcileEntry(c.cacheDir, t.path, t.mtimeNano, t.sizeBytes, t.sessionID, t.sanitizedDir, t.state); rerr == nil || e != nil {
					// reconcileEntry returns a usable entry even when the
					// cache write failed (err set, entry non-nil); a nil
					// entry means the source could not be read, skip it.
					oc = outcome{entry: e, built: true}
				}
				if oc.entry == nil {
					continue
				}
				mu.Lock()
				next[t.path] = oc.entry
				if oc.built {
					built++
				}
				mu.Unlock()
			}
		}()
	}
	for _, t := range targets {
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return built, ctx.Err()
		case jobs <- t:
		}
	}
	close(jobs)
	wg.Wait()

	c.mu.Lock()
	c.entries = next
	c.mu.Unlock()
	return built, nil
}

// Search scans the in-memory cache for query, falling back to a direct
// read of any source whose cached fingerprint no longer matches (or is
// absent), so the result is identical to a direct scan, never stale. It
// shares the worker pool, recency cap and display order with the live
// Search via finishSearch.
func (c *ContentCache) Search(ctx context.Context, query, cwdFilter string, limit int) ([]SearchHit, error) {
	if query == "" {
		return nil, fmt.Errorf("query required")
	}
	root, err := ProjectsRoot()
	if err != nil {
		return nil, err
	}
	lowerQ := strings.ToLower(query)
	targets, err := gatherTargets(root, cwdFilter)
	if err != nil {
		return nil, err
	}

	scan := func(ctx context.Context, t searchTarget) []SearchHit {
		c.mu.RLock()
		e := c.entries[t.path]
		c.mu.RUnlock()
		if e != nil && e.MtimeNano == t.mtimeNano && e.SizeBytes == t.sizeBytes {
			return searchUnits(e, lowerQ, limit)
		}
		// Missing or changed since the last reconcile (the live session
		// being written right now is the usual case): read the source so
		// the hit is never lost to a stale cache.
		hits, _ := searchFile(ctx, t.path, t.sessionID, t.sanitizedDir, lowerQ, t.state, limit)
		return hits
	}
	return finishSearch(ctx, targets, limit, scan), nilOrCtxErr(ctx)
}

// searchUnits matches lowerQ against a cached entry's prose. It mirrors
// extractMatchedTextLine's match and searchFile's hit shape exactly, so a
// cache hit and a direct scan produce identical SearchHits.
func searchUnits(e *cacheEntry, lowerQ string, capLeft int) []SearchHit {
	var hits []SearchHit
	for _, u := range e.Units {
		if !containsFoldString(u.Text, lowerQ) {
			continue
		}
		lowerText := strings.ToLower(u.Text)
		idx := strings.Index(lowerText, lowerQ)
		if idx < 0 {
			continue
		}
		hits = append(hits, SearchHit{
			SessionID:   e.SessionID,
			SessionName: e.Name,
			SessionDir:  e.SanitizedDir,
			Cwd:         unsanitizeCwd(e.SanitizedDir),
			Snippet:     snippetAround(u.Text, idx, len(lowerQ), 200),
			Role:        u.Role,
			LineNumber:  u.SourceLine,
			State:       e.State,
		})
		if capLeft > 0 && len(hits) >= capLeft {
			break
		}
	}
	return hits
}
