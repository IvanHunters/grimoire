package discovery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeAssistantLine builds one assistant JSONL event whose text body is
// `filler` repeated to about `approxBytes`, optionally embedding `hit`
// once near the end so the pre-filter has to scan the whole line before
// deciding. Mirrors the real corpus, where most lines are long and the
// query is absent.
func makeAssistantLine(approxBytes int, hit string) string {
	const filler = "the quick brown fox reviewed the pull request and refactored the handler "
	var b strings.Builder
	for b.Len() < approxBytes {
		b.WriteString(filler)
	}
	body := b.String()
	if hit != "" {
		body += " " + hit
	}
	// JSON-escape is unnecessary for this filler (no quotes/backslashes).
	return `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + body + `"}]}}`
}

// writeBenchTranscript writes `lines` assistant events of ~lineBytes each.
// Every `hitEvery`-th line embeds the needle so matches are sparse, like
// a real search. Returns the file path.
func writeBenchTranscript(tb testing.TB, dir, sessionID string, lines, lineBytes, hitEvery int, needle string) string {
	tb.Helper()
	path := filepath.Join(dir, sessionID+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		tb.Fatalf("create: %v", err)
	}
	defer f.Close()
	w := f
	// A header line first so ReadHeader has an ai-title to return.
	fmt.Fprintln(w, `{"type":"user","cwd":"/tmp/x","message":{"role":"user","content":"start of session kickoff prompt"}}`)
	for i := 0; i < lines; i++ {
		hit := ""
		if hitEvery > 0 && i%hitEvery == 0 {
			hit = needle
		}
		fmt.Fprintln(w, makeAssistantLine(lineBytes, hit))
	}
	return path
}

func BenchmarkContainsFold(b *testing.B) {
	line := []byte(makeAssistantLine(4096, ""))
	lineHit := []byte(makeAssistantLine(4096, "kubernetes"))
	cyr := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"длинный ответ про деплой КЛАСТЕРА и прочее"}]}}`)
	b.Run("ascii-miss", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = containsFold(line, "kubernetes")
		}
	})
	b.Run("ascii-hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = containsFold(lineHit, "kubernetes")
		}
	})
	b.Run("cyrillic", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = containsFold(cyr, "кластера")
		}
	})
}

func BenchmarkExtractSearchable(b *testing.B) {
	dir := b.TempDir()
	// ~8 MB transcript, matches sparse (irrelevant to extraction cost).
	path := writeBenchTranscript(b, dir, "bench-uuid", 4000, 2048, 500, "kubernetes")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		units, err := ExtractSearchable(f)
		f.Close()
		if err != nil {
			b.Fatal(err)
		}
		if len(units) == 0 {
			b.Fatal("expected units")
		}
	}
}

func BenchmarkReconcileEntry(b *testing.B) {
	cacheRoot := b.TempDir()
	srcDir := b.TempDir()
	path := writeBenchTranscript(b, srcDir, "bench-uuid", 4000, 2048, 500, "kubernetes")
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	mt, sz := info.ModTime().UnixNano(), info.Size()
	// Warm the cache once so the hit path is what we measure.
	if _, err := reconcileEntry(cacheRoot, path, mt, sz, "bench-uuid", "-x", SessionStateActive); err != nil {
		b.Fatal(err)
	}

	b.Run("cache-hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := reconcileEntry(cacheRoot, path, mt, sz, "bench-uuid", "-x", SessionStateActive); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("rebuild", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			// A changed fingerprint forces the extract+store path.
			if _, err := reconcileEntry(cacheRoot, path, mt+int64(i)+1, sz, "bench-uuid", "-x", SessionStateActive); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkSearchFile(b *testing.B) {
	dir := b.TempDir()
	// 4000 lines of ~2KB each ≈ 8 MB transcript, matches every 500th line.
	path := writeBenchTranscript(b, dir, "bench-uuid", 4000, 2048, 500, "kubernetes")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hits, err := searchFile(ctx, path, "bench-uuid", "-tmp-x", "kubernetes", SessionStateActive, 100)
		if err != nil {
			b.Fatal(err)
		}
		if len(hits) == 0 {
			b.Fatal("expected hits")
		}
	}
}

func BenchmarkSearchCorpus(b *testing.B) {
	root := b.TempDir()
	b.Setenv("CLAUDE_PROJECTS_DIR", root)
	// 20 project dirs × 8 transcripts × 1000 lines of ~1KB ≈ 160 MB,
	// a sparse match. Representative of a mid-size real corpus scan.
	for d := 0; d < 20; d++ {
		dir := filepath.Join(root, fmt.Sprintf("-proj-%d", d))
		if err := os.MkdirAll(dir, 0755); err != nil {
			b.Fatal(err)
		}
		for s := 0; s < 8; s++ {
			writeBenchTranscript(b, dir, fmt.Sprintf("uuid-%d-%d", d, s), 1000, 1024, 400, "kubernetes")
		}
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Search(ctx, "kubernetes", "", 100); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkContentCacheSearch(b *testing.B) {
	root := b.TempDir()
	b.Setenv("CLAUDE_PROJECTS_DIR", root)
	for d := 0; d < 20; d++ {
		dir := filepath.Join(root, fmt.Sprintf("-proj-%d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for s := 0; s < 8; s++ {
			writeBenchTranscript(b, dir, fmt.Sprintf("uuid-%d-%d", d, s), 1000, 1024, 400, "kubernetes")
		}
	}
	cache := NewContentCache(b.TempDir())
	if _, err := cache.Reconcile(context.Background()); err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cache.Search(ctx, "kubernetes", "", 100); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkContentCacheReconcileWarm measures an incremental reconcile
// over an already-warm cache (nothing changed): the steady-state cost the
// background loop pays on each tick.
func BenchmarkContentCacheReconcileWarm(b *testing.B) {
	root := b.TempDir()
	b.Setenv("CLAUDE_PROJECTS_DIR", root)
	for d := 0; d < 20; d++ {
		dir := filepath.Join(root, fmt.Sprintf("-proj-%d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for s := 0; s < 8; s++ {
			writeBenchTranscript(b, dir, fmt.Sprintf("uuid-%d-%d", d, s), 1000, 1024, 400, "kubernetes")
		}
	}
	cache := NewContentCache(b.TempDir())
	ctx := context.Background()
	if _, err := cache.Reconcile(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cache.Reconcile(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSearchRealCorpus runs against the user's actual
// ~/.claude/projects tree so the numbers reflect the real 3+ GB corpus,
// not a synthetic one. Skipped unless BENCH_REAL_CORPUS names the query,
// e.g. BENCH_REAL_CORPUS=kubernetes go test -bench SearchRealCorpus.
func BenchmarkSearchRealCorpus(b *testing.B) {
	query := os.Getenv("BENCH_REAL_CORPUS")
	if query == "" {
		b.Skip("set BENCH_REAL_CORPUS=<query> to benchmark against ~/.claude/projects")
	}
	if _, err := ProjectsRoot(); err != nil {
		b.Skipf("no projects root: %v", err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Search(ctx, query, "", 100); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkContentCacheRealCorpus builds the content cache over the real
// ~/.claude/projects tree once (reported separately), then measures warm
// cache searches. Same gate as BenchmarkSearchRealCorpus.
func BenchmarkContentCacheRealCorpus(b *testing.B) {
	query := os.Getenv("BENCH_REAL_CORPUS")
	if query == "" {
		b.Skip("set BENCH_REAL_CORPUS=<query> to benchmark against ~/.claude/projects")
	}
	if _, err := ProjectsRoot(); err != nil {
		b.Skipf("no projects root: %v", err)
	}
	cache := NewContentCache(b.TempDir())
	ctx := context.Background()
	start := time.Now()
	built, err := cache.Reconcile(ctx)
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("cold reconcile built %d entries in %s", built, time.Since(start))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cache.Search(ctx, query, "", 100); err != nil {
			b.Fatal(err)
		}
	}
}
