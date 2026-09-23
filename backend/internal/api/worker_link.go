package api

import "github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"

// workerBelongsTo reports whether a daemon worker belongs to a session,
// using identifiers only.
//
// A worker is ours when its own id is one the session answers to (the id
// it is addressed by, or its transcript's uuid), or when we recorded the
// link ourselves at the moment we started or attached it. Display names
// play no part: claude picks and rewrites them, and two unrelated
// sessions can share one, so a name can neither prove nor disprove
// ownership.
func workerBelongsTo(job daemon.Record, sessionID string, identities []string, linkedTo map[string]string) bool {
	for _, id := range identities {
		if id == "" {
			continue
		}
		if job.SessionID == id || job.Short == id {
			return true
		}
	}
	// Recorded links are keyed by worker id and hold SESSION ids, so
	// they are compared against the session's own id only. Comparing
	// them against a transcript uuid as well would conflate the two:
	// a worker linked to the session that owns that transcript would be
	// claimed here by a different session that merely points at it.
	if sessionID == "" {
		return false
	}
	return linkedTo[job.SessionID] == sessionID || linkedTo[job.Short] == sessionID
}
