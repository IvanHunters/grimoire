package discovery

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// cacheEntry is the pre-extracted searchable content of one transcript,
// plus the {mtime,size} of the source it was built from. The source
// fingerprint is how a cache read stays honest: an entry is trusted only
// while the source still has exactly that mtime and size, so a changed
// transcript is never searched through a stale blob.
type cacheEntry struct {
	SourcePath   string
	MtimeNano    int64
	SizeBytes    int64
	SessionID    string
	SanitizedDir string
	State        string
	Name         string // ai-title / first-prompt, same source as TranscriptViewer
	Units        []SearchableUnit
}

// cacheFileName maps a source path to the (collision-free) name of its
// cache blob. A hash keeps it flat and filesystem-safe regardless of how
// deep or oddly-named the source path is.
func cacheFileName(sourcePath string) string {
	sum := sha256.Sum256([]byte(sourcePath))
	return hex.EncodeToString(sum[:16]) + ".gob"
}

// loadCacheEntry reads a cached entry. ok is false when the blob is
// absent or unreadable/corrupt: both mean "rebuild", never an error the
// caller has to handle, so a damaged cache self-heals on the next scan.
func loadCacheEntry(cacheRoot, sourcePath string) (*cacheEntry, bool) {
	f, err := os.Open(filepath.Join(cacheRoot, cacheFileName(sourcePath)))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	var e cacheEntry
	if err := gob.NewDecoder(f).Decode(&e); err != nil {
		return nil, false
	}
	return &e, true
}

// storeCacheEntry writes an entry atomically: encode to a temp file in
// the same directory, then rename over the target, so a concurrent
// reader never sees a half-written blob.
func storeCacheEntry(cacheRoot string, e *cacheEntry) error {
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return err
	}
	final := filepath.Join(cacheRoot, cacheFileName(e.SourcePath))
	tmp, err := os.CreateTemp(cacheRoot, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := gob.NewEncoder(tmp).Encode(e); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, final)
}

// reconcileEntry returns the searchable content for a source, using the
// cache when the source is unchanged ({mtime,size} match) and otherwise
// re-extracting and refreshing the cache. This is the incremental heart
// of the content cache: an unchanged corpus costs one small cache read
// per file, and only touched files pay re-extraction.
func reconcileEntry(cacheRoot, sourcePath string, mtimeNano, sizeBytes int64, sessionID, sanitizedDir, state string) (*cacheEntry, error) {
	if cached, ok := loadCacheEntry(cacheRoot, sourcePath); ok &&
		cached.MtimeNano == mtimeNano && cached.SizeBytes == sizeBytes {
		// Source unchanged: the metadata fields can still drift (a session
		// moved between the live tree and a shelf keeps its bytes but
		// changes state), so refresh them from the caller without touching
		// the expensive Units.
		cached.SessionID = sessionID
		cached.SanitizedDir = sanitizedDir
		cached.State = state
		return cached, nil
	}

	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, err
	}
	units, err := ExtractSearchable(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	// Capture the session name at extraction time (same source as the
	// live scan's lazy ReadHeader) so a cache hit needs no extra disk read
	// to label a match.
	var name string
	if hdr, herr := ReadHeader(sourcePath); herr == nil {
		name = hdr.Name
	}
	e := &cacheEntry{
		SourcePath:   sourcePath,
		MtimeNano:    mtimeNano,
		SizeBytes:    sizeBytes,
		SessionID:    sessionID,
		SanitizedDir: sanitizedDir,
		State:        state,
		Name:         name,
		Units:        units,
	}
	// A failed cache write must not fail the search: the entry is still
	// returned, we just do not get the speed-up next time.
	if err := storeCacheEntry(cacheRoot, e); err != nil {
		return e, fmt.Errorf("cache store: %w", err)
	}
	return e, nil
}
