package discovery

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The process-wide content cache. SearchSessions and the MCP search tool
// go through SearchCached, which uses this once StartContentCache has set
// it and otherwise falls back to a direct scan. Guarded by cacheMu so the
// startup write and request-time reads don't race.
var (
	cacheMu      sync.RWMutex
	defaultCache *ContentCache
)

// SearchCacheRoot is where the content-cache blobs live: a sibling of the
// projects tree (not inside it, so the cache dir is never mistaken for a
// project), overridable with CLAUDE_SEARCH_CACHE_DIR for tests.
func SearchCacheRoot() (string, error) {
	if v := os.Getenv("CLAUDE_SEARCH_CACHE_DIR"); v != "" {
		return v, nil
	}
	root, err := ProjectsRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(root), ".markdown-editor-search-cache"), nil
}

// StartContentCache installs the process content cache and launches a
// background reconcile loop. It returns immediately — the first (cold)
// reconcile runs in the goroutine, so server startup never blocks on
// walking the corpus. Until that first pass finishes, SearchCached still
// returns correct results via the cache's per-file read-through; it just
// is not accelerated yet. The loop stops when ctx is cancelled.
func StartContentCache(ctx context.Context, cacheDir string, interval time.Duration, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	c := NewContentCache(cacheDir)
	cacheMu.Lock()
	defaultCache = c
	cacheMu.Unlock()

	go func() {
		start := time.Now()
		if built, err := c.Reconcile(ctx); err != nil {
			if ctx.Err() == nil {
				logger.Warn("content cache initial reconcile failed", slog.Any("error", err))
			}
		} else {
			logger.Info("content cache warmed",
				slog.Int("entries_built", built),
				slog.Duration("took", time.Since(start)))
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := c.Reconcile(ctx); err != nil && ctx.Err() == nil {
					logger.Warn("content cache reconcile failed", slog.Any("error", err))
				}
			}
		}
	}()
}

// SearchCached runs a session-content search through the process content
// cache when it is installed, otherwise a direct scan. Request handlers
// call this; the cache stays an internal optimisation of Search's
// contract (same results, never stale).
func SearchCached(ctx context.Context, query, cwdFilter string, limit int) ([]SearchHit, error) {
	cacheMu.RLock()
	c := defaultCache
	cacheMu.RUnlock()
	if c != nil {
		return c.Search(ctx, query, cwdFilter, limit)
	}
	return Search(ctx, query, cwdFilter, limit)
}
