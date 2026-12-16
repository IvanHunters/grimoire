package discovery

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTranscriptFile(t *testing.T, path, userText string) (mtimeNano, size int64) {
	t.Helper()
	line := `{"type":"user","message":{"role":"user","content":"` + userText + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().UnixNano(), info.Size()
}

func TestCacheEntry_RoundTrips(t *testing.T) {
	cacheRoot := t.TempDir()
	want := &cacheEntry{
		SourcePath:   "/x/y/sess.jsonl",
		MtimeNano:    123,
		SizeBytes:    456,
		SessionID:    "sess",
		SanitizedDir: "-x-y",
		State:        SessionStateActive,
		Units:        []SearchableUnit{{SourceLine: 2, Role: "user", Text: "hello kubernetes"}},
	}
	if err := storeCacheEntry(cacheRoot, want); err != nil {
		t.Fatalf("store: %v", err)
	}
	got, ok := loadCacheEntry(cacheRoot, want.SourcePath)
	if !ok {
		t.Fatal("load returned ok=false for a just-stored entry")
	}
	if got.SessionID != "sess" || len(got.Units) != 1 || got.Units[0].Text != "hello kubernetes" {
		t.Errorf("round-trip mismatch: %#v", got)
	}
}

func TestLoadCacheEntry_MissAndCorrupt(t *testing.T) {
	cacheRoot := t.TempDir()
	if _, ok := loadCacheEntry(cacheRoot, "/nope.jsonl"); ok {
		t.Error("expected miss for absent entry")
	}
	// A corrupt blob must read as a miss (rebuild), not an error.
	if err := os.WriteFile(filepath.Join(cacheRoot, cacheFileName("/bad.jsonl")), []byte("not gob"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCacheEntry(cacheRoot, "/bad.jsonl"); ok {
		t.Error("expected miss for corrupt entry")
	}
}

func TestReconcileEntry_BuildsThenReusesThenRebuilds(t *testing.T) {
	cacheRoot := t.TempDir()
	src := filepath.Join(t.TempDir(), "sess.jsonl")
	mt, sz := writeTranscriptFile(t, src, "deploy kubernetes")

	// First call: cache miss, extracts and stores.
	e1, err := reconcileEntry(cacheRoot, src, mt, sz, "sess", "-x", SessionStateActive)
	if err != nil {
		t.Fatalf("reconcile build: %v", err)
	}
	if len(e1.Units) != 1 || e1.Units[0].Text != "deploy kubernetes" {
		t.Fatalf("unexpected units: %#v", e1.Units)
	}
	if _, ok := loadCacheEntry(cacheRoot, src); !ok {
		t.Fatal("reconcile did not persist the entry")
	}

	// Second call, same {mtime,size}: served from cache. Prove it did NOT
	// re-read the source by rewriting the source bytes WITHOUT changing
	// the fingerprint we pass; a cache hit must still return the old text.
	if err := os.WriteFile(src, []byte(`{"type":"user","message":{"role":"user","content":"SECRET NEW"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e2, err := reconcileEntry(cacheRoot, src, mt, sz, "sess", "-x", SessionStateActive)
	if err != nil {
		t.Fatalf("reconcile reuse: %v", err)
	}
	if e2.Units[0].Text != "deploy kubernetes" {
		t.Errorf("expected cached text on unchanged fingerprint, got %q", e2.Units[0].Text)
	}

	// Third call with a changed fingerprint: rebuilds from the source.
	info, _ := os.Stat(src)
	e3, err := reconcileEntry(cacheRoot, src, info.ModTime().UnixNano(), info.Size(), "sess", "-x", SessionStateActive)
	if err != nil {
		t.Fatalf("reconcile rebuild: %v", err)
	}
	if e3.Units[0].Text != "SECRET NEW" {
		t.Errorf("expected rebuilt text after fingerprint change, got %q", e3.Units[0].Text)
	}
}

// A session that merely moved between the live tree and a shelf keeps its
// bytes; only its state label changes. The cache must reflect the new
// state without paying re-extraction.
func TestReconcileEntry_RefreshesStateOnCacheHit(t *testing.T) {
	cacheRoot := t.TempDir()
	src := filepath.Join(t.TempDir(), "sess.jsonl")
	mt, sz := writeTranscriptFile(t, src, "some text")

	if _, err := reconcileEntry(cacheRoot, src, mt, sz, "sess", "-x", SessionStateActive); err != nil {
		t.Fatal(err)
	}
	got, err := reconcileEntry(cacheRoot, src, mt, sz, "sess", "-x", SessionStateArchived)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != SessionStateArchived {
		t.Errorf("state = %q, want archived after a cache hit with a new label", got.State)
	}
}
