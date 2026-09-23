package api

import (
	"net/http"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/claude/discovery"

	"github.com/go-chi/chi/v5"

	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

// SessionTranscriptRef answers "where does this session's transcript
// actually live".
//
// A quick terminal is addressed by a `global-*` handle while claude
// writes its JSONL under the worker's own uuid, so the two differ. While
// the worker runs, the manager holds the mapping in memory; once it is
// stopped, this record is the only thing left that can point at the
// transcript. The sidebar uses it to REOPEN a stopped session instead of
// spawning an empty one under the same handle.
//
// An empty daemonUuid is a normal answer, not an error: most sessions are
// addressed by their own uuid and need no indirection.
func (h *Handler) SessionTranscriptRef(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "id")
	if sessionID == "" {
		http.Error(w, "Session ID required", http.StatusBadRequest)
		return
	}
	if h.db == nil {
		writeJSON(w, map[string]string{"sessionId": sessionID, "daemonUuid": ""})
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	uuid, err := storage.NewSessionStorage(h.db).GetSessionDaemonUUID(ctx, sessionID)
	if err != nil {
		h.logger.Error("read transcript ref", "session_id", sessionID, "error", err)
		http.Error(w, "failed to read transcript reference", http.StatusInternalServerError)
		return
	}

	// Whether a transcript actually exists is a separate question from
	// where it would live: a session stopped before its first exchange
	// has a mapping but no file. Answering only the first question is
	// how "open" produced a blank window with nothing to explain it, so
	// the caller is told which of the two cases it is.
	lookup := uuid
	if lookup == "" {
		lookup = sessionID
	}
	hasTranscript := false
	if _, pathErr := discovery.SessionPath(lookup); pathErr == nil {
		hasTranscript = true
	}

	// Whether a worker is RUNNING is asked of the daemon, not of the
	// manager's listing: after a backend restart the listing can lose
	// track of a session whose worker is very much alive (and possibly
	// blocked waiting for an answer). Judging by the listing alone sent
	// the user to a read-only transcript of a session they could have
	// simply resumed talking to.
	hasLiveWorker := false
	if jobs, jobErr := (&daemon.Client{Logger: h.logger}).ListSessions(); jobErr == nil {
		for _, j := range jobs {
			// Matched against the transcript uuid as well as the id the
			// row carries: a resumed session runs under the former while
			// the sidebar still addresses it by the latter, and checking
			// only the id reported this running session as stopped.
			if WorkerMatchesSession(j.Name, j.SessionID, sessionID) ||
				(uuid != "" && WorkerMatchesSession(j.Name, j.SessionID, uuid)) {
				hasLiveWorker = true
				break
			}
		}
	}

	writeJSON(w, map[string]any{
		"sessionId":     sessionID,
		"daemonUuid":    uuid,
		"hasTranscript": hasTranscript,
		"hasLiveWorker": hasLiveWorker,
	})
}

// RegisterSessionTranscriptRefRoute mounts the lookup, through a
// function so the routing test drives the path the server serves.
func RegisterSessionTranscriptRefRoute(r chi.Router, h *Handler) {
	r.Get("/sessions/{id}/transcript-ref", h.SessionTranscriptRef)
}
