package api

import (
	"strings"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
)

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

	// A dispatch token settles it. It is not a title claude invented:
	// our own spawn writes it, and the daemon roster carries the same
	// uuid in launch.sessionId. When a recorded link disagrees with it,
	// the link is wrong — links have been seen pointing at the wrong
	// session, which put one session's running worker on another's row.
	if continued := continuedTranscript(job.Name); continued != "" {
		for _, id := range identities {
			if id == continued {
				return true
			}
		}
		return false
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

// continuedTranscript returns the transcript a worker was dispatched to
// continue, or "" when it was not dispatched as a continuation.
//
// The token is written by this codebase when it spawns the worker
// (`grimoire-resume-<uuid>` / `grimoire-fork-<uuid>`), and the daemon
// records the same uuid as launch.sessionId — so it identifies the
// transcript exactly. `grimoire-<id>` is a plain spawn: the id is the
// session's own and says nothing about a continuation.
func continuedTranscript(name string) string {
	rest, ok := strings.CutPrefix(name, "grimoire-")
	if !ok {
		return ""
	}
	for _, kind := range []string{"resume-", "fork-"} {
		if after, found := strings.CutPrefix(rest, kind); found {
			return after
		}
	}
	return ""
}
