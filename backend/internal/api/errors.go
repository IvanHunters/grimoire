package api

import (
	"errors"
	"net/http"

	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

// writeStoreError maps a storage error to an HTTP response and reports whether
// it wrote one. A wrapped not-found sentinel becomes 404; every other error is
// a 500, so an infrastructure failure (timeout, decode error, shutdown) is
// never reported to the client as a missing resource. Returns false (writes
// nothing) when err is nil so callers can use it as a guard.
func (h *Handler) writeStoreError(w http.ResponseWriter, op string, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case errors.Is(err, storage.ErrNoteNotFound),
		errors.Is(err, storage.ErrTaskNotFound),
		errors.Is(err, storage.ErrProjectNotFound),
		errors.Is(err, storage.ErrFolderNotFound):
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
	default:
		if h.logger != nil {
			h.logger.Error(op, "error", err)
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
	return true
}
