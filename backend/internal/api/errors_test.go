package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

func TestWriteStoreError(t *testing.T) {
	h := &Handler{}

	// A wrapped not-found sentinel is a 404.
	rec := httptest.NewRecorder()
	if !h.writeStoreError(rec, "get note", fmt.Errorf("%w: x", storage.ErrNoteNotFound)) {
		t.Fatal("expected writeStoreError to handle a not-found error")
	}
	if rec.Code != http.StatusNotFound {
		t.Errorf("not-found mapped to %d, want 404", rec.Code)
	}

	// Any other error is a 500, never a 404: a DB failure must not read as
	// "resource missing".
	rec = httptest.NewRecorder()
	if !h.writeStoreError(rec, "get note", errors.New("connection reset")) {
		t.Fatal("expected writeStoreError to handle a generic error")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("database error mapped to %d, want 500", rec.Code)
	}

	// nil writes nothing and returns false.
	rec = httptest.NewRecorder()
	if h.writeStoreError(rec, "get note", nil) {
		t.Error("writeStoreError(nil) returned true")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("writeStoreError(nil) wrote status %d", rec.Code)
	}
}
