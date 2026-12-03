package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// deleteRequest builds a DELETE request carrying the chi {id} URL param the
// handler reads.
func deleteRequest(id string) *http.Request {
	r := httptest.NewRequest(http.MethodDelete, "/api/tasks/"+id, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", id)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// A delete that matches no row must surface as 404, not 204 (which would tell
// the caller the row was removed) and not 500 (which would hide the real cause).
func TestDeleteTaskHTTP_NotFoundIs404(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("no match returns 404", func(mt *mtest.T) {
		h := &Handler{db: mt.DB, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(0)}))

		w := httptest.NewRecorder()
		h.DeleteTask(w, deleteRequest("missing"))

		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for a task that does not exist, got %d", w.Code)
		}
	})
}

func TestDeleteProjectHTTP_NotFoundIs404(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("no match returns 404", func(mt *mtest.T) {
		h := &Handler{db: mt.DB, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(0)}))

		w := httptest.NewRecorder()
		h.DeleteProject(w, deleteRequest("missing"))

		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for a project that does not exist, got %d", w.Code)
		}
	})
}
