package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.mongodb.org/mongo-driver/bson"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

// A quick terminal is addressed by a `global-*` handle, but claude writes
// its transcript under the worker's own uuid. That link lives only in the
// manager's memory, so once the worker is stopped nothing connects the
// handle to the file — and opening the session again started an empty
// one on top of a transcript that was sitting right there on disk.
// Persisting the uuid is what makes a stopped session openable.
func TestTranscriptRefReturnsThePersistedWorkerUUID(t *testing.T) {
	h := folderHandler(t)
	const handle = "global-ruz3rm"
	const workerUUID = "2bc24b37-03a3-408b-90df-bea0658d8564"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)
	if err := ss.UpsertSessionDaemonUUID(ctx, handle, workerUUID); err != nil {
		t.Fatalf("persist worker uuid: %v", err)
	}

	rec := httptest.NewRecorder()
	h.SessionTranscriptRef(rec, requestWithID(http.MethodGet, "/api/sessions/"+handle+"/transcript-ref", handle))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}

	var got struct {
		SessionID  string `json:"sessionId"`
		DaemonUUID string `json:"daemonUuid"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.DaemonUUID != workerUUID {
		t.Fatalf("daemonUuid = %q, want %q", got.DaemonUUID, workerUUID)
	}
}

// Nothing recorded for a session is a normal answer, not an error: most
// sessions are addressed by their own uuid and need no mapping at all.
func TestTranscriptRefIsEmptyWhenNothingWasRecorded(t *testing.T) {
	h := folderHandler(t)

	rec := httptest.NewRecorder()
	h.SessionTranscriptRef(rec, requestWithID(http.MethodGet, "/api/sessions/global-unknown/transcript-ref", "global-unknown"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got struct {
		DaemonUUID string `json:"daemonUuid"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.DaemonUUID != "" {
		t.Fatalf("daemonUuid = %q, want empty", got.DaemonUUID)
	}
}

// Recording the worker uuid must not disturb the name the sidebar shows:
// the two are written by different paths at different times, and an
// earlier version of this kind of write is what once clobbered one
// session's title with another's.
func TestRecordingTheUUIDKeepsTheName(t *testing.T) {
	h := folderHandler(t)
	const handle = "global-named"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)
	if err := ss.UpsertSessionName(ctx, handle, "ревью доки"); err != nil {
		t.Fatalf("seed name: %v", err)
	}
	if err := ss.UpsertSessionDaemonUUID(ctx, handle, "2bc24b37-03a3-408b-90df-bea0658d8564"); err != nil {
		t.Fatalf("persist uuid: %v", err)
	}

	var doc struct {
		Name       string `bson:"name"`
		DaemonUUID string `bson:"daemon_uuid"`
	}
	if err := h.db.Collection("sessions").FindOne(ctx, bson.M{"_id": handle}).Decode(&doc); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if doc.Name != "ревью доки" {
		t.Fatalf("name = %q, want it untouched", doc.Name)
	}
	if doc.DaemonUUID == "" {
		t.Fatal("daemon uuid was not stored")
	}
}

// The route has to reach the handler with the id filled in; a typo in the
// path pattern would surface as an empty id and a 400 at runtime only.
func TestTranscriptRefRoute(t *testing.T) {
	h := folderHandler(t)
	const handle = "global-routed"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := storage.NewSessionStorage(h.db).UpsertSessionDaemonUUID(ctx, handle, "aaaaaaaa-0000-0000-0000-000000000000"); err != nil {
		t.Fatalf("persist uuid: %v", err)
	}

	r := chi.NewRouter()
	RegisterSessionTranscriptRefRoute(r, h)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions/"+handle+"/transcript-ref", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("body is not json: %s", rec.Body.String())
	}
}

// A mapping is not the same as a transcript: a session stopped before
// its first exchange has the former and not the latter. Reporting only
// the mapping is what left "open" showing a blank window with nothing
// to explain it, so the two are answered separately.
func TestTranscriptRefSeparatesMappingFromExistence(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	h := folderHandler(t)
	const handle = "global-nofile"
	const workerUUID = "cccccccc-0000-0000-0000-000000000000"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := storage.NewSessionStorage(h.db).UpsertSessionDaemonUUID(ctx, handle, workerUUID); err != nil {
		t.Fatalf("persist uuid: %v", err)
	}

	decode := func() (string, bool) {
		rec := httptest.NewRecorder()
		h.SessionTranscriptRef(rec, requestWithID(http.MethodGet, "/api/sessions/"+handle+"/transcript-ref", handle))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
		}
		var got struct {
			DaemonUUID    string `json:"daemonUuid"`
			HasTranscript bool   `json:"hasTranscript"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return got.DaemonUUID, got.HasTranscript
	}

	uuid, has := decode()
	if uuid != workerUUID {
		t.Fatalf("daemonUuid = %q, want %q", uuid, workerUUID)
	}
	if has {
		t.Fatal("hasTranscript is true while no file exists")
	}

	// Now give the worker a transcript and ask again.
	seedTranscript(t, root, "/Users/ivan/work", workerUUID)
	uuid, has = decode()
	if uuid != workerUUID {
		t.Fatalf("daemonUuid changed to %q", uuid)
	}
	if !has {
		t.Fatal("hasTranscript is false although the file is on disk")
	}
}

// A resumed or forked session's DaemonUUID points at the transcript it
// CAME FROM, which usually belongs to another session already. Recording
// that as "this session's transcript" is how several stopped rows all
// opened the same conversation — and how one of them showed the history
// of a session that was still running.
func TestMappingRefusesATranscriptOwnedByAnotherSession(t *testing.T) {
	h := folderHandler(t)
	const parent = "7a2d978a-3071-4f9b-b9f4-e9cdb1fd813b"
	const child = "4c8b5aa2-45ec-4d46-84c2-21d02bca1238"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)

	// The parent exists as a session in its own right.
	if _, err := h.db.Collection("sessions").InsertOne(ctx, bson.M{
		"_id": parent, "name": "Реализовать утвержденные изменения PR",
	}); err != nil {
		t.Fatalf("seed parent: %v", err)
	}

	if err := ss.UpsertSessionDaemonUUID(ctx, child, parent); err != nil {
		t.Fatalf("upsert returned an error: %v", err)
	}

	got, err := ss.GetSessionDaemonUUID(ctx, child)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got != "" {
		t.Fatalf("mapping = %q, want it refused: %s belongs to another session", got, parent)
	}
}

// The ordinary case must keep working: a uuid nothing else claims is a
// legitimate target.
func TestMappingAcceptsAnUnclaimedTranscript(t *testing.T) {
	h := folderHandler(t)
	const handle = "global-fresh"
	const workerUUID = "dddddddd-0000-0000-0000-000000000000"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)
	if err := ss.UpsertSessionDaemonUUID(ctx, handle, workerUUID); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := ss.GetSessionDaemonUUID(ctx, handle)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got != workerUUID {
		t.Fatalf("mapping = %q, want %q", got, workerUUID)
	}
}

// The mapping is a record of where a session's history IS, not a cache
// of the last worker seen. When a click accidentally spawns a fresh
// worker — which is what happens if the attach misses — that worker's
// uuid must not replace the pointer to the real transcript, or the
// history becomes unreachable and the row opens blank again.
func TestMappingIsNotOverwrittenByALaterWorker(t *testing.T) {
	h := folderHandler(t)
	const handle = "4c8b5aa2-45ec-4d46-84c2-21d02bca1238"
	const realTranscript = "bc0e25c3-2f5e-4e83-90e8-2ae5d4126eb0"
	const freshEmptyWorker = "bfd1a487-e5f0-0000-0000-000000000000"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)

	if err := ss.UpsertSessionDaemonUUID(ctx, handle, realTranscript); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := ss.UpsertSessionDaemonUUID(ctx, handle, freshEmptyWorker); err != nil {
		t.Fatalf("second write: %v", err)
	}

	got, err := ss.GetSessionDaemonUUID(ctx, handle)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got != realTranscript {
		t.Fatalf("mapping = %q, want the original %q kept", got, realTranscript)
	}
}

// Saving a session must not erase the transcript pointer. SaveSession
// replaced the whole document, so every save silently dropped any field
// the struct does not carry — and the pointer was then refilled with
// whatever worker happened to be starting, which is how the links kept
// coming back broken after a page reload.
func TestSavingASessionKeepsItsTranscriptPointer(t *testing.T) {
	h := folderHandler(t)
	const handle = "global-saved"
	const transcript = "eeeeeeee-0000-0000-0000-000000000000"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ss := storage.NewSessionStorage(h.db)

	if err := ss.UpsertSessionDaemonUUID(ctx, handle, transcript); err != nil {
		t.Fatalf("record pointer: %v", err)
	}
	if err := ss.SaveSession(ctx, &models.ClaudeSession{
		ID: handle, Name: "a session", Status: "active",
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	got, err := ss.GetSessionDaemonUUID(ctx, handle)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got != transcript {
		t.Fatalf("pointer = %q after save, want %q kept", got, transcript)
	}
}
