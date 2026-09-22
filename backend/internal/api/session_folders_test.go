package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

func TestNormalizeFolderName(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"plain", "Cozystack PR", "Cozystack PR", false},
		{"trims surrounding space", "  ТТК  ", "ТТК", false},
		{"collapses inner whitespace", "Cozystack\tPR", "Cozystack PR", false},
		{"strips newlines", "a\nb", "a b", false},
		{"empty is rejected", "", "", true},
		{"whitespace-only is rejected", "   \t ", "", true},
		{"over-long is rejected", strings.Repeat("я", maxFolderNameRunes+1), "", true},
		{"at the limit is kept", strings.Repeat("я", maxFolderNameRunes), strings.Repeat("я", maxFolderNameRunes), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeFolderName(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeFolderName(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeFolderName(%q) returned error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("normalizeFolderName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// One client for the whole package. Dialing per test cost seconds each
// and made a 3s-timeout test skip itself while its neighbours passed,
// which reads as "covered" while proving nothing.
var (
	testMongoOnce   sync.Once
	testMongoClient *mongo.Client
	testMongoErr    error
)

func testMongo() (*mongo.Client, error) {
	testMongoOnce.Do(func() {
		uri := os.Getenv("MONGODB_URI")
		if uri == "" {
			uri = "mongodb://localhost:27017"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
		if err != nil {
			testMongoErr = err
			return
		}
		if err := client.Ping(ctx, nil); err != nil {
			testMongoErr = err
			return
		}
		testMongoClient = client
	})
	return testMongoClient, testMongoErr
}

// testDB hands back a scratch database that is dropped when the test
// ends. Mongo is part of this project's dev loop (docker compose up -d),
// so a missing one is a skip rather than a failure — but when it IS
// there the folder handlers run against the real driver, not a stand-in.
func testDB(t *testing.T) *mongo.Database {
	t.Helper()
	client, err := testMongo()
	if err != nil {
		t.Skipf("no usable MongoDB: %v", err)
	}
	// One database per test so parallel-safe and leak-free: a leftover
	// folder from a neighbouring test would silently change the counts
	// these tests assert on.
	db := client.Database("md_editor_folders_test_" + strings.ReplaceAll(t.Name(), "/", "_"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.Drop(ctx); err != nil {
		t.Fatalf("drop scratch db: %v", err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = db.Drop(dropCtx)
	})
	return db
}

func folderHandler(t *testing.T) *Handler {
	t.Helper()
	h := testHandler()
	h.db = testDB(t)
	return h
}

// postFolder creates one folder through the handler and returns it.
func postFolder(t *testing.T, h *Handler, name string) models.SessionFolder {
	t.Helper()
	body := strings.NewReader(`{"name":` + strconv.Quote(name) + `}`)
	req := httptest.NewRequest(http.MethodPost, "/api/session-folders", body)
	rec := httptest.NewRecorder()
	h.CreateSessionFolder(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("CreateSessionFolder(%q) status = %d, want 200 (body %s)", name, rec.Code, rec.Body.String())
	}
	var out models.SessionFolder
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode created folder: %v", err)
	}
	return out
}

func listFolders(t *testing.T, h *Handler) sessionFoldersResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ListSessionFolders(rec, httptest.NewRequest(http.MethodGet, "/api/session-folders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ListSessionFolders status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	var out sessionFoldersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode folder list: %v", err)
	}
	return out
}

// assignRequest builds the PUT that drops a session into a folder.
func assignRequest(folderID, sessionID string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/session-folders/"+folderID+"/sessions/"+sessionID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", folderID)
	rctx.URLParams.Add("sessionId", sessionID)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func TestCreateAndListSessionFolders(t *testing.T) {
	h := folderHandler(t)

	first := postFolder(t, h, "Cozystack PR")
	second := postFolder(t, h, "  ТТК  ")

	if first.ID == "" || second.ID == "" {
		t.Fatalf("folders must get ids, got %q and %q", first.ID, second.ID)
	}
	if second.Name != "ТТК" {
		t.Fatalf("name = %q, want the trimmed %q", second.Name, "ТТК")
	}
	if first.Position == second.Position {
		t.Fatalf("both folders got position %d; positions must differ so the order is stable", first.Position)
	}

	got := listFolders(t, h)
	if len(got.Folders) != 2 {
		t.Fatalf("listed %d folders, want 2", len(got.Folders))
	}
	if got.Folders[0].Position > got.Folders[1].Position {
		t.Fatalf("folders came back unsorted: %+v", got.Folders)
	}
	if len(got.Members) != 0 {
		t.Fatalf("fresh folders must have no members, got %v", got.Members)
	}
}

func TestCreateSessionFolderRejectsBlankName(t *testing.T) {
	h := folderHandler(t)

	req := httptest.NewRequest(http.MethodPost, "/api/session-folders", strings.NewReader(`{"name":"   "}`))
	rec := httptest.NewRecorder()
	h.CreateSessionFolder(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a blank name (body %s)", rec.Code, rec.Body.String())
	}
	if len(listFolders(t, h).Folders) != 0 {
		t.Fatal("a rejected name must not leave a folder behind")
	}
}

// A session belongs to at most one folder: assigning it to a second one
// moves it rather than listing it twice. This is what lets the sidebar
// render folders as disjoint sections.
func TestAssignSessionMovesItBetweenFolders(t *testing.T) {
	h := folderHandler(t)
	a := postFolder(t, h, "A")
	b := postFolder(t, h, "B")
	const sid = "global-abc123"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest(a.ID, sid))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign to A status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if got := listFolders(t, h).Members[sid]; got != a.ID {
		t.Fatalf("after assigning to A, member folder = %q, want %q", got, a.ID)
	}

	rec = httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest(b.ID, sid))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign to B status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	members := listFolders(t, h).Members
	if got := members[sid]; got != b.ID {
		t.Fatalf("after moving to B, member folder = %q, want %q", got, b.ID)
	}
	if len(members) != 1 {
		t.Fatalf("session must hold exactly one membership, got %v", members)
	}
}

func TestAssignSessionRejectsUnknownFolder(t *testing.T) {
	h := folderHandler(t)

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest("no-such-folder", "global-abc123"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for an unknown folder (body %s)", rec.Code, rec.Body.String())
	}
	if len(listFolders(t, h).Members) != 0 {
		t.Fatal("a rejected assignment must not create a membership")
	}
}

func TestRemoveSessionFromFolder(t *testing.T) {
	h := folderHandler(t)
	a := postFolder(t, h, "A")
	const sid = "global-abc123"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest(a.ID, sid))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, want 200", rec.Code)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/session-folders/members/"+sid, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("sessionId", sid)
	rec = httptest.NewRecorder()
	h.RemoveSessionFolder(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
	if rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if len(listFolders(t, h).Members) != 0 {
		t.Fatalf("membership survived removal: %v", listFolders(t, h).Members)
	}
}

func TestRenameSessionFolder(t *testing.T) {
	h := folderHandler(t)
	a := postFolder(t, h, "Old")

	req := httptest.NewRequest(http.MethodPut, "/api/session-folders/"+a.ID, strings.NewReader(`{"name":"New"}`))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", a.ID)
	rec := httptest.NewRecorder()
	h.UpdateSessionFolder(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
	if rec.Code != http.StatusOK {
		t.Fatalf("rename status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}

	folders := listFolders(t, h).Folders
	if len(folders) != 1 || folders[0].Name != "New" {
		t.Fatalf("after rename folders = %+v, want one named New", folders)
	}
}

// Deleting a folder must not leave its sessions pointing at a folder
// that is gone — the sidebar would render an empty ghost section.
func TestDeleteFolderDropsItsMemberships(t *testing.T) {
	h := folderHandler(t)
	a := postFolder(t, h, "A")
	b := postFolder(t, h, "B")
	const doomed = "global-doomed"
	const kept = "global-kept"

	for folder, sid := range map[string]string{a.ID: doomed, b.ID: kept} {
		rec := httptest.NewRecorder()
		h.AssignSessionFolder(rec, assignRequest(folder, sid))
		if rec.Code != http.StatusOK {
			t.Fatalf("assign %s status = %d", sid, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/session-folders/"+a.ID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", a.ID)
	rec := httptest.NewRecorder()
	h.DeleteSessionFolder(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}

	got := listFolders(t, h)
	if len(got.Folders) != 1 || got.Folders[0].ID != b.ID {
		t.Fatalf("folders after delete = %+v, want only B", got.Folders)
	}
	if _, still := got.Members[doomed]; still {
		t.Fatalf("membership of the deleted folder survived: %v", got.Members)
	}
	if got.Members[kept] != b.ID {
		t.Fatalf("unrelated membership was disturbed: %v", got.Members)
	}
}

// The unpin route puts the literal "members" where DELETE /{id} expects
// a folder id. chi is supposed to prefer the static segment, but that is
// a third-party precedence rule, so it gets asserted against a real
// router instead of assumed: if chi ever routed the unpin call into
// DeleteSessionFolder, unpinning one session would delete a whole
// folder, and nothing else in the suite would notice.
func TestUnpinRouteDoesNotHitFolderDelete(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Keep me")
	const sid = "global-pinned"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest(folder.ID, sid))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, want 200", rec.Code)
	}

	r := chi.NewRouter()
	RegisterSessionFolderRoutes(r, h)

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/session-folders/members/"+sid, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("unpin status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}

	got := listFolders(t, h)
	if len(got.Folders) != 1 {
		t.Fatalf("unpinning removed the folder itself: %+v", got.Folders)
	}
	if len(got.Members) != 0 {
		t.Fatalf("unpin left the membership behind: %v", got.Members)
	}
}

// The assign route must reach AssignSessionFolder with BOTH params
// filled; a missing sessionId would surface as a 400 from the handler.
func TestAssignRouteCarriesBothParams(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Target")

	r := chi.NewRouter()
	RegisterSessionFolderRoutes(r, h)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/session-folders/"+folder.ID+"/sessions/global-xyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign via router status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if got := listFolders(t, h).Members["global-xyz"]; got != folder.ID {
		t.Fatalf("member folder = %q, want %q", got, folder.ID)
	}
}
