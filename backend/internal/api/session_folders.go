package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

// maxFolderNameRunes caps a folder name at what the sidebar chip row can
// show without the chips wrapping into an unreadable stack.
const maxFolderNameRunes = 40

// sessionFoldersResponse is what the sidebar loads in one request: the
// folders themselves plus the session-id → folder-id map, so it can both
// draw the chips and group the list without a second round trip.
type sessionFoldersResponse struct {
	Folders []*models.SessionFolder               `json:"folders"`
	Members map[string]models.SessionFolderMember `json:"members"`
}

// normalizeFolderName trims a user-typed name and flattens any internal
// whitespace to single spaces, so a name pasted with a newline in it
// cannot break the chip row or produce two folders that look identical.
func normalizeFolderName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" {
		return "", errors.New("folder name is empty")
	}
	if utf8.RuneCountInString(name) > maxFolderNameRunes {
		return "", fmt.Errorf("folder name is longer than %d characters", maxFolderNameRunes)
	}
	return name, nil
}

// folderStore builds the storage handle these endpoints work through.
func (h *Handler) folderStore() *storage.MongoStorage {
	return storage.NewMongoStorage(h.db)
}

func folderCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// ListSessionFolders returns every folder plus the membership map.
func (h *Handler) ListSessionFolders(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := folderCtx(r)
	defer cancel()

	store := h.folderStore()
	folders, err := store.ListSessionFolders(ctx)
	if err != nil {
		h.logger.Error("list session folders", "error", err)
		http.Error(w, "failed to list session folders", http.StatusInternalServerError)
		return
	}
	members, err := store.ListSessionFolderMembers(ctx)
	if err != nil {
		h.logger.Error("list session folder members", "error", err)
		http.Error(w, "failed to list session folder members", http.StatusInternalServerError)
		return
	}
	// Fold in what the daemon says is running. One call per listing, and
	// the listing is loaded rarely — far cheaper than the sidebar asking
	// per row, and it is the only place that can answer for a session
	// whose worker answers to a different id.
	if jobs, jobErr := (&daemon.Client{Logger: h.logger}).ListSessionsCached(); jobErr == nil {
		members = attachLiveState(members, jobs, h.workerLinks())
	} else {
		h.logger.Warn("live state for folders unavailable (listing without it)", "error", jobErr)
	}

	writeJSON(w, sessionFoldersResponse{Folders: folders, Members: members})
}

// CreateSessionFolder makes a new, empty folder.
func (h *Handler) CreateSessionFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	name, err := normalizeFolderName(body.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	folder, err := h.folderStore().CreateSessionFolder(ctx, name)
	if err != nil {
		h.logger.Error("create session folder", "error", err)
		http.Error(w, "failed to create session folder", http.StatusInternalServerError)
		return
	}
	writeJSON(w, folder)
}

// UpdateSessionFolder renames a folder.
func (h *Handler) UpdateSessionFolder(w http.ResponseWriter, r *http.Request) {
	folderID := chi.URLParam(r, "id")
	if folderID == "" {
		http.Error(w, "folder id is required", http.StatusBadRequest)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	name, err := normalizeFolderName(body.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	folder, err := h.folderStore().RenameSessionFolder(ctx, folderID, name)
	if errors.Is(err, storage.ErrSessionFolderNotFound) {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.Error("rename session folder", "error", err, "folder_id", folderID)
		http.Error(w, "failed to rename session folder", http.StatusInternalServerError)
		return
	}
	writeJSON(w, folder)
}

// DeleteSessionFolder removes a folder; its sessions become unfiled.
func (h *Handler) DeleteSessionFolder(w http.ResponseWriter, r *http.Request) {
	folderID := chi.URLParam(r, "id")
	if folderID == "" {
		http.Error(w, "folder id is required", http.StatusBadRequest)
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	err := h.folderStore().DeleteSessionFolder(ctx, folderID)
	if errors.Is(err, storage.ErrSessionFolderNotFound) {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.Error("delete session folder", "error", err, "folder_id", folderID)
		http.Error(w, "failed to delete session folder", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "deleted", "id": folderID})
}

// AssignSessionFolder pins a session to a folder, moving it out of any
// folder it was in before.
func (h *Handler) AssignSessionFolder(w http.ResponseWriter, r *http.Request) {
	folderID := chi.URLParam(r, "id")
	sessionID := chi.URLParam(r, "sessionId")
	if folderID == "" || sessionID == "" {
		http.Error(w, "folder id and session id are required", http.StatusBadRequest)
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	// The name snapshot is optional: an older client, or a re-file done
	// from a row whose session is already gone, simply sends nothing and
	// the stored snapshot is left as it is.
	var body struct {
		Name string `json:"name"`
		Cwd  string `json:"cwd"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	err := h.folderStore().AssignSessionFolder(ctx, sessionID, folderID, body.Name, body.Cwd)
	if errors.Is(err, storage.ErrSessionFolderNotFound) {
		http.Error(w, "folder not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.Error("assign session to folder", "error", err, "folder_id", folderID, "session_id", sessionID)
		http.Error(w, "failed to assign session to folder", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"sessionId": sessionID, "folderId": folderID, "name": body.Name})
}

// RemoveSessionFolder unpins a session from whatever folder holds it.
// This is how a folder gets emptied: unpin its sessions one by one.
func (h *Handler) RemoveSessionFolder(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "sessionId")
	if sessionID == "" {
		http.Error(w, "session id is required", http.StatusBadRequest)
		return
	}

	ctx, cancel := folderCtx(r)
	defer cancel()

	if err := h.folderStore().RemoveSessionFolder(ctx, sessionID); err != nil {
		h.logger.Error("remove session from folder", "error", err, "session_id", sessionID)
		http.Error(w, "failed to remove session from folder", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"sessionId": sessionID, "folderId": ""})
}

// RegisterSessionFolderRoutes mounts every folder endpoint on r. The
// unpin path puts the literal "members" where a folder id would go, so
// it is registered here beside DELETE /{id} and covered by a routing
// test rather than trusted to chi's precedence rules by eye.
func RegisterSessionFolderRoutes(r chi.Router, h *Handler) {
	r.Get("/session-folders", h.ListSessionFolders)
	r.Post("/session-folders", h.CreateSessionFolder)
	r.Put("/session-folders/{id}", h.UpdateSessionFolder)
	r.Delete("/session-folders/{id}", h.DeleteSessionFolder)
	r.Put("/session-folders/{id}/sessions/{sessionId}", h.AssignSessionFolder)
	r.Delete("/session-folders/members/{sessionId}", h.RemoveSessionFolder)
}
