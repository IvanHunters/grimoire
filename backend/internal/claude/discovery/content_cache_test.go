package discovery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fmtHits renders a hit list into a stable comparable string so the cache
// path and the direct scan can be asserted identical field-for-field.
func fmtHits(hits []SearchHit) string {
	s := ""
	for _, h := range hits {
		s += fmt.Sprintf("%s|%d|%s|%s|%s|%s|%s\n",
			h.SessionID, h.LineNumber, h.Role, h.State, h.SessionName, h.SessionDir, h.Snippet)
	}
	return s
}

func seedCorpus(t *testing.T, root string) {
	t.Helper()
	d1 := filepath.Join(root, "-proj-a")
	d2 := filepath.Join(root, "-proj-b")
	os.MkdirAll(d1, 0o755)
	os.MkdirAll(d2, 0o755)
	writeSearchFixture(t, d1, "uuid-a1", "deploy KUBERNETES to the cluster", "rolling out the deploy")
	writeSearchFixture(t, d1, "uuid-a2", "unrelated note about coffee", "nothing to see")
	writeSearchFixture(t, d2, "uuid-b1", "деплой КЛАСТЕРА в прод", "готово")
	writeSearchFixture(t, d2, "uuid-b2", "temperature 300 K measured", "assistant reply kubernetes")
}

// The load-bearing correctness property: a cache search returns exactly
// what a direct scan returns, field for field, for ASCII, Cyrillic and a
// folds-to-ASCII rune. If these ever diverge the cache is lying.
func TestContentCache_SearchMatchesDirectScan(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	seedCorpus(t, root)

	cache := NewContentCache(t.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	for _, q := range []string{"kubernetes", "кластера", "k", "deploy", "coffee", "absent-term"} {
		direct, err := Search(context.Background(), q, "", 100)
		if err != nil {
			t.Fatalf("direct Search(%q): %v", q, err)
		}
		cached, err := cache.Search(context.Background(), q, "", 100)
		if err != nil {
			t.Fatalf("cache Search(%q): %v", q, err)
		}
		if fmtHits(direct) != fmtHits(cached) {
			t.Errorf("query %q: cache and direct scan disagree\nDIRECT:\n%sCACHE:\n%s", q, fmtHits(direct), fmtHits(cached))
		}
	}
}

// A file written after the last reconcile must not lose its new matches:
// the fingerprint no longer matches, so the cache search reads the source
// directly. This is the live-session-being-typed case.
func TestContentCache_ReadsThroughOnStaleEntry(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	dir := filepath.Join(root, "-proj")
	os.MkdirAll(dir, 0o755)
	path := writeSearchFixture(t, dir, "uuid-live", "original content here", "")

	cache := NewContentCache(t.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Nothing matches yet.
	if hits, _ := cache.Search(context.Background(), "freshterm", "", 100); len(hits) != 0 {
		t.Fatalf("unexpected hits before edit: %d", len(hits))
	}

	// Append a new matching line WITHOUT reconciling again.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, `{"type":"user","message":{"role":"user","content":"a freshterm appeared"}}`)
	f.Close()

	hits, err := cache.Search(context.Background(), "freshterm", "", 100)
	if err != nil {
		t.Fatalf("cache search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("stale entry not read through: got %d hits, want 1", len(hits))
	}
}

// Reconcile must forget a source that disappeared, so a deleted session
// stops being searched through the cache.
func TestContentCache_ReconcileForgetsRemovedSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	dir := filepath.Join(root, "-proj")
	os.MkdirAll(dir, 0o755)
	path := writeSearchFixture(t, dir, "uuid-gone", "ephemeral kubernetes note", "")

	cache := NewContentCache(t.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	cache.mu.RLock()
	had := len(cache.entries)
	cache.mu.RUnlock()
	if had != 1 {
		t.Fatalf("expected 1 entry after first reconcile, got %d", had)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	cache.mu.RLock()
	left := len(cache.entries)
	cache.mu.RUnlock()
	if left != 0 {
		t.Errorf("reconcile kept %d entries after the source was removed, want 0", left)
	}
}

// Search and Reconcile run concurrently in production (a background
// reconcile loop beside live searches). Published entries must never be
// mutated in place, or a reader races the refresh. Run under -race.
func TestContentCache_ConcurrentSearchAndReconcile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	seedCorpus(t, root)

	cache := NewContentCache(t.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	// Reconcilers: keep refreshing the map (metadata label churns because
	// a session's dir/state is re-derived each pass).
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					_, _ = cache.Reconcile(context.Background())
				}
			}
		}()
	}
	// Searchers: read the entries concurrently.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					_, _ = cache.Search(context.Background(), "kubernetes", "", 50)
				}
			}
		}()
	}
	time.Sleep(150 * time.Millisecond)
	close(done)
	wg.Wait()
}

// A query made of JSON-escaped characters ('&', '<', '>') must be found:
// the raw line stores them as & etc, so the raw-byte pre-filter would
// miss them, but the decoded text matches. Both the direct scan and the
// cache must find it, and agree.
func TestSearch_FindsJSONEscapedQuery(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)
	dir := filepath.Join(root, "-proj")
	os.MkdirAll(dir, 0o755)
	// Raw bytes: the content holds the escaped form the writer emits.
	// Decoded, it is "cd x && y".
	raw := `{"type":"user","message":{"role":"user","content":"cd x && y"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "esc.jsonl"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	direct, err := Search(context.Background(), "&&", "", 100)
	if err != nil {
		t.Fatalf("direct Search: %v", err)
	}
	if len(direct) != 1 {
		t.Fatalf("direct scan missed the escaped match: got %d hits", len(direct))
	}

	cache := NewContentCache(t.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	cached, err := cache.Search(context.Background(), "&&", "", 100)
	if err != nil {
		t.Fatalf("cache Search: %v", err)
	}
	if fmtHits(direct) != fmtHits(cached) {
		t.Errorf("escaped-query divergence\nDIRECT:\n%sCACHE:\n%s", fmtHits(direct), fmtHits(cached))
	}
}

// containsFoldString must agree with the []byte containsFold, so the
// cache prefilter and the scan prefilter never diverge.
func TestContainsFoldString_MatchesBytes(t *testing.T) {
	hays := []string{"Deploy KUBERNETES", "деплой КЛАСТЕРА", "300 K reading", "İ dot", "plain ascii", ""}
	needles := []string{"kubernetes", "кластера", "k", "i", "ascii", "zzz", ""}
	for _, h := range hays {
		for _, n := range needles {
			if got, want := containsFoldString(h, n), containsFold([]byte(h), n); got != want {
				t.Errorf("containsFoldString(%q,%q)=%v but containsFold=%v", h, n, got, want)
			}
		}
	}
}
