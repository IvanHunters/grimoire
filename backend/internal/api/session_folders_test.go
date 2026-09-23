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
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"github.com/ivanohotnikov/markdown-editor/internal/storage"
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
	// these tests assert on. Mongo caps a database name at 63 bytes, so
	// the test name is truncated rather than passed through whole.
	name := "mdfolders_" + strings.ReplaceAll(t.Name(), "/", "_")
	if len(name) > 60 {
		name = name[:60]
	}
	db := client.Database(name)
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

// assignRequest builds the PUT that drops a session into a folder,
// carrying the name snapshot the sidebar sends along.
func assignRequest(folderID, sessionID string) *http.Request {
	return assignRequestNamed(folderID, sessionID, "session "+sessionID)
}

func assignRequestNamed(folderID, sessionID, name string) *http.Request {
	body := strings.NewReader(`{"name":` + strconv.Quote(name) + `,"cwd":"/tmp/work"}`)
	req := httptest.NewRequest(http.MethodPut, "/api/session-folders/"+folderID+"/sessions/"+sessionID, body)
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
	if got := listFolders(t, h).Members[sid].FolderID; got != a.ID {
		t.Fatalf("after assigning to A, member folder = %q, want %q", got, a.ID)
	}

	rec = httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequest(b.ID, sid))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign to B status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	members := listFolders(t, h).Members
	if got := members[sid].FolderID; got != b.ID {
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
	if got.Members[kept].FolderID != b.ID {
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
	if got := listFolders(t, h).Members["global-xyz"].FolderID; got != folder.ID {
		t.Fatalf("member folder = %q, want %q", got, folder.ID)
	}
}

// A session that is killed before it ever writes a transcript vanishes
// from every listing the sidebar can reach — live, by-project and the
// archive shelf alike — so the folder it was filed into has nothing left
// to draw a row from. The membership therefore carries the name the
// session had when it was filed, captured while it definitely existed.
func TestMembershipKeepsTheNameSnapshot(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "1244aa08-4fb6-4d68-beb6-b5e971c94e0e"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, "pr #3800 review cozystack"))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}

	member := listFolders(t, h).Members[sid]
	if member.FolderID != folder.ID {
		t.Fatalf("folder id = %q, want %q", member.FolderID, folder.ID)
	}
	if member.Name != "pr #3800 review cozystack" {
		t.Fatalf("name = %q, want the snapshot taken at filing time", member.Name)
	}
	if member.Cwd != "/tmp/work" {
		t.Fatalf("cwd = %q, want /tmp/work", member.Cwd)
	}
}

// Re-filing a session must not blank a name that was captured earlier:
// the sidebar can only send a name for a session it can still see, and
// a move done from a stale row would otherwise erase the one record of
// what the session was called.
func TestReassignKeepsAnEarlierNameWhenNoneIsSent(t *testing.T) {
	h := folderHandler(t)
	a := postFolder(t, h, "A")
	b := postFolder(t, h, "B")
	const sid = "global-named"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(a.ID, sid, "the real name"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first assign status = %d", rec.Code)
	}

	// Second assign sends no body at all.
	req := httptest.NewRequest(http.MethodPut, "/api/session-folders/"+b.ID+"/sessions/"+sid, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", b.ID)
	rctx.URLParams.Add("sessionId", sid)
	rec = httptest.NewRecorder()
	h.AssignSessionFolder(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
	if rec.Code != http.StatusOK {
		t.Fatalf("second assign status = %d (body %s)", rec.Code, rec.Body.String())
	}

	member := listFolders(t, h).Members[sid]
	if member.FolderID != b.ID {
		t.Fatalf("folder id = %q, want %q", member.FolderID, b.ID)
	}
	if member.Name != "the real name" {
		t.Fatalf("name = %q, want the earlier snapshot to survive", member.Name)
	}
}

// Memberships written before names were snapshotted carry no name, and
// their session may already be unreachable through every listing. The
// backend still holds one authoritative record of the name — the
// sessions collection — so the listing fills the gap from there rather
// than leaving the sidebar to render a bare uuid.
func TestListFillsMissingNamesFromTheSessionsCollection(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "1244aa08-4fb6-4d68-beb6-b5e971c94e0e"

	// A membership as older builds wrote it: folder only, no name.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.db.Collection("session_folder_members").InsertOne(ctx, bson.M{
		"_id": sid, "folder_id": folder.ID, "added_at": time.Now(),
	}); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	if _, err := h.db.Collection("sessions").InsertOne(ctx, bson.M{
		"_id": sid, "name": "pr #3800 review cozystack", "working_dir": "/Users/ivan/magnit-tech",
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	member := listFolders(t, h).Members[sid]
	if member.Name != "pr #3800 review cozystack" {
		t.Fatalf("name = %q, want it filled in from the sessions collection", member.Name)
	}
	if member.Cwd != "/Users/ivan/magnit-tech" {
		t.Fatalf("cwd = %q, want it filled in too", member.Cwd)
	}
}

// "Kill Session" must never reach the delete route. The two differ by
// one query parameter on the same verb — `?transcript=true` moves the
// JSONL to trash — and a stop action that shares a path with a destroy
// action is one typo away from destroying history. KillSession has no
// such parameter to get wrong.
func TestKillSessionRouteIsSeparateFromDelete(t *testing.T) {
	h := testHandler()

	r := chi.NewRouter()
	RegisterSessionKillRoute(r, h)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/global-abc/kill", nil))
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("kill status = %d, want 200/204 (body %s)", rec.Code, rec.Body.String())
	}

	// The kill handler must not accept the transcript-dropping switch.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/global-abc/kill?transcript=true", nil))
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("kill with a stray param status = %d, want it ignored", rec.Code)
	}
}

// The sidebar falls back to a shortened id when it has no name to show.
// If such a row is re-filed, that placeholder must not be written over
// a real name captured earlier — it looks like a name but carries no
// information, and it would make the loss permanent.
func TestSnapshotIgnoresAnIdShapedName(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "1244aa08-4fb6-4d68-beb6-b5e971c94e0e"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, "pr #3800 review cozystack"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first assign status = %d", rec.Code)
	}

	for _, placeholder := range []string{sid, sid[:8]} {
		rec = httptest.NewRecorder()
		h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, placeholder))
		if rec.Code != http.StatusOK {
			t.Fatalf("re-assign with %q status = %d", placeholder, rec.Code)
		}
		if got := listFolders(t, h).Members[sid].Name; got != "pr #3800 review cozystack" {
			t.Fatalf("after re-filing with %q the name became %q, want the real name kept", placeholder, got)
		}
	}
}

// Killing sessions from a folder must leave the folder itself intact:
// the user asked for them to be stopped, not unfiled. Nothing in the
// kill path should touch membership, and this pins that so a future
// change to KillSession cannot quietly empty a folder.
func TestKillingASessionLeavesItInItsFolder(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "global-infolder"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, "a session"))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d", rec.Code)
	}

	r := chi.NewRouter()
	RegisterSessionKillRoute(r, h)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/"+sid+"/kill", nil))
	if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("kill status = %d (body %s)", rec.Code, rec.Body.String())
	}

	member, still := listFolders(t, h).Members[sid]
	if !still {
		t.Fatal("killing the session removed it from its folder")
	}
	if member.FolderID != folder.ID {
		t.Fatalf("folder id = %q, want %q", member.FolderID, folder.ID)
	}
	if member.Name != "a session" {
		t.Fatalf("name = %q, want the snapshot to survive the kill", member.Name)
	}
}

// The sidebar has to know a session's transcript uuid BEFORE the user
// clicks: a filed row whose worker runs under that uuid is a live
// session, and drawing it as stopped is what sent the user to a
// read-only transcript of work that was still going.
func TestListExposesTheTranscriptUUID(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const handle = "4c8b5aa2-45ec-4d46-84c2-21d02bca1238"
	const workerUUID = "bc0e25c3-2f5e-4e83-90e8-2ae5d4126eb0"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, handle, "4386 коzi ревью пр"))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d", rec.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := storage.NewSessionStorage(h.db).UpsertSessionDaemonUUID(ctx, handle, workerUUID); err != nil {
		t.Fatalf("persist uuid: %v", err)
	}

	member := listFolders(t, h).Members[handle]
	if member.DaemonUUID != workerUUID {
		t.Fatalf("member.daemonUuid = %q, want %q", member.DaemonUUID, workerUUID)
	}
}

// Renaming a session writes the new name to its own record. The folder
// listing carries a name too — a snapshot taken when the session was
// filed — and that snapshot must not win, or a rename appears to do
// nothing for every filed row. The snapshot exists only for sessions
// that no longer have a record to read.
func TestListPrefersTheCurrentNameOverTheSnapshot(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "global-renamed"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, "old name"))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d", rec.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := storage.NewSessionStorage(h.db).UpsertSessionName(ctx, sid, "new name"); err != nil {
		t.Fatalf("rename: %v", err)
	}

	if got := listFolders(t, h).Members[sid].Name; got != "new name" {
		t.Fatalf("member name = %q, want the renamed %q", got, "new name")
	}
}

// With no record to read, the snapshot is what keeps the row nameable.
func TestListFallsBackToTheSnapshot(t *testing.T) {
	h := folderHandler(t)
	folder := postFolder(t, h, "Work")
	const sid = "global-vanished"

	rec := httptest.NewRecorder()
	h.AssignSessionFolder(rec, assignRequestNamed(folder.ID, sid, "filed as this"))
	if rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d", rec.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.db.Collection("sessions").DeleteOne(ctx, bson.M{"_id": sid}); err != nil {
		t.Fatalf("remove record: %v", err)
	}

	if got := listFolders(t, h).Members[sid].Name; got != "filed as this" {
		t.Fatalf("member name = %q, want the snapshot %q", got, "filed as this")
	}
}
