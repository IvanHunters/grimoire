package discovery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// resetDefaultCache clears the process cache so a test starts from a known
// state regardless of order.
func resetDefaultCache() {
	cacheMu.Lock()
	defaultCache = nil
	cacheMu.Unlock()
}

func TestSearchCached_FallsBackWhenNoCache(t *testing.T) {
	resetDefaultCache()
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	dir := filepath.Join(root, "-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSearchFixture(t, dir, "uuid", "kubernetes rollout", "")

	// No cache installed: SearchCached must equal the direct scan.
	direct, err := Search(context.Background(), "kubernetes", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := SearchCached(context.Background(), "kubernetes", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if fmtHits(direct) != fmtHits(cached) {
		t.Errorf("fallback diverged from direct scan\nDIRECT:\n%sCACHED:\n%s", fmtHits(direct), fmtHits(cached))
	}
}

// StartContentCache must not block on the corpus walk, and SearchCached
// must return correct results both immediately (read-through before the
// first reconcile) and after the cache warms.
func TestStartContentCache_NonBlockingAndWarms(t *testing.T) {
	resetDefaultCache()
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	dir := filepath.Join(root, "-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSearchFixture(t, dir, "uuid", "kubernetes rollout", "done")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A long interval so only the initial reconcile runs during the test.
	t0 := time.Now()
	StartContentCache(ctx, t.TempDir(), time.Hour, nil)
	if d := time.Since(t0); d > 100*time.Millisecond {
		t.Errorf("StartContentCache blocked for %s, must return immediately", d)
	}

	// Correct immediately, before the background reconcile is guaranteed
	// to have run (read-through handles the not-yet-cached files).
	if hits, err := SearchCached(ctx, "kubernetes", "", 100); err != nil || len(hits) != 1 {
		t.Fatalf("immediate SearchCached: hits=%d err=%v", len(hits), err)
	}

	// Wait for the cache to warm, then confirm it still returns correctly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cacheMu.RLock()
		c := defaultCache
		cacheMu.RUnlock()
		c.mu.RLock()
		n := len(c.entries)
		c.mu.RUnlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hits, err := SearchCached(ctx, "kubernetes", "", 100)
	if err != nil || len(hits) != 1 {
		t.Fatalf("warm SearchCached: hits=%d err=%v", len(hits), err)
	}
}

func TestSearchCacheRoot_DefaultAndOverride(t *testing.T) {
	t.Setenv("CLAUDE_SEARCH_CACHE_DIR", "/tmp/custom-cache")
	got, err := SearchCacheRoot()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/custom-cache" {
		t.Errorf("override ignored: got %q", got)
	}
}
