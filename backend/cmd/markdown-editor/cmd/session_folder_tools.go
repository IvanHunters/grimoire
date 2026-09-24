package cmd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"github.com/ivanohotnikov/markdown-editor/internal/storage"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// sessionFolderNameMaxRunes mirrors api.maxFolderNameRunes: the sidebar
// chip row wraps into an unreadable stack past this, so the MCP path must
// enforce the same cap the HTTP path does. Kept in sync by hand because
// the two live in different packages; the number is a display constraint,
// not a data one.
const sessionFolderNameMaxRunes = 40

// normalizeSessionFolderName trims a name and flattens internal
// whitespace to single spaces (so a pasted newline can't break the chip
// row or forge a look-alike folder), then enforces the length cap.
// Mirrors api.normalizeFolderName so a folder made from MCP and one made
// from the UI obey the same rules.
func normalizeSessionFolderName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" {
		return "", errors.New("folder name is empty")
	}
	if utf8.RuneCountInString(name) > sessionFolderNameMaxRunes {
		return "", fmt.Errorf("folder name is longer than %d characters", sessionFolderNameMaxRunes)
	}
	return name, nil
}

// resolveSessionFolderByName maps a folder name to its id. Matching is
// case-insensitive on the trimmed name. It returns an error when nothing
// matches, and when more than one folder shares the name — there the
// caller must disambiguate with folder_id rather than have the tool pick
// one at random. The ambiguity error names the candidate ids.
func resolveSessionFolderByName(folders []*models.SessionFolder, name string) (string, error) {
	want := strings.TrimSpace(name)
	if want == "" {
		return "", errors.New("folder_name is empty")
	}
	var matches []string
	for _, f := range folders {
		if strings.EqualFold(strings.TrimSpace(f.Name), want) {
			matches = append(matches, f.ID)
		}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no session folder named %q", name)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("%d session folders are named %q; pass folder_id instead (candidates: %s)",
			len(matches), name, strings.Join(matches, ", "))
	}
}

// sessionFolderText is the one-line result wrapper these tools return, so
// each handler ends in a single readable statement instead of the nested
// CallToolResult literal repeated a dozen times.
func sessionFolderText(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{mcp.NewTextContent(msg)}}
}

// registerSessionFolderTools wires the MCP tools for session folders (the
// hand-made groups in the sessions sidebar) and for filing sessions into
// them. They reach the same storage as the HTTP /session-folders
// endpoints, so a change made here shows up in the sidebar on its next
// poll. A session lives in at most one folder, so move_session_to_folder
// re-files rather than duplicating.
func registerSessionFolderTools(s *server.MCPServer, ctx *MCPContext) {
	// list_session_folders — folders plus the sessions filed in each.
	s.AddTool(
		mcp.NewTool("list_session_folders",
			mcp.WithDescription("List session folders (the hand-made groups in the sessions sidebar) and the sessions filed in each. Use this to get the folder id that move_session_to_folder, rename_session_folder and delete_session_folder need."),
		),
		func(reqCtx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			folders, err := ctx.store.ListSessionFolders(timeoutCtx)
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			members, err := ctx.store.ListSessionFolderMembers(timeoutCtx)
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			byFolder := make(map[string][]models.SessionFolderMember, len(folders))
			for _, m := range members {
				byFolder[m.FolderID] = append(byFolder[m.FolderID], m)
			}

			var sb strings.Builder
			fmt.Fprintf(&sb, "Found %d session folder(s):\n\n", len(folders))
			for _, f := range folders {
				ms := byFolder[f.ID]
				fmt.Fprintf(&sb, "📁 %s (`%s`) — %d session(s)\n", f.Name, f.ID, len(ms))
				for _, m := range ms {
					label := m.Name
					if label == "" {
						label = m.SessionID
					}
					fmt.Fprintf(&sb, "   - %s (`%s`)\n", label, m.SessionID)
				}
			}
			return sessionFolderText(sb.String()), nil
		},
	)

	// create_session_folder
	s.AddTool(
		mcp.NewTool("create_session_folder",
			mcp.WithDescription("Create a new, empty session folder. Returns its id for filing sessions into with move_session_to_folder."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Folder display name (max 40 characters)")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			name, err := normalizeSessionFolderName(request.GetString("name", ""))
			if err != nil {
				return sessionFolderText("Error: " + err.Error()), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			folder, err := ctx.store.CreateSessionFolder(timeoutCtx, name)
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			return sessionFolderText(fmt.Sprintf("Created session folder %q (`%s`)", folder.Name, folder.ID)), nil
		},
	)

	// rename_session_folder
	s.AddTool(
		mcp.NewTool("rename_session_folder",
			mcp.WithDescription("Rename a session folder. The sessions filed in it are untouched."),
			mcp.WithString("folder_id", mcp.Required(), mcp.Description("Folder id (from list_session_folders)")),
			mcp.WithString("name", mcp.Required(), mcp.Description("New display name (max 40 characters)")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			folderID := request.GetString("folder_id", "")
			if folderID == "" {
				return sessionFolderText("Error: folder_id is required"), nil
			}
			name, err := normalizeSessionFolderName(request.GetString("name", ""))
			if err != nil {
				return sessionFolderText("Error: " + err.Error()), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			folder, err := ctx.store.RenameSessionFolder(timeoutCtx, folderID, name)
			if errors.Is(err, storage.ErrSessionFolderNotFound) {
				return sessionFolderText(fmt.Sprintf("No session folder with id %q", folderID)), nil
			}
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			return sessionFolderText(fmt.Sprintf("Renamed session folder to %q (`%s`)", folder.Name, folder.ID)), nil
		},
	)

	// delete_session_folder
	s.AddTool(
		mcp.NewTool("delete_session_folder",
			mcp.WithDescription("Delete a session folder. Its sessions are NOT deleted — they just become unfiled (no folder). Transcripts are untouched."),
			mcp.WithString("folder_id", mcp.Required(), mcp.Description("Folder id (from list_session_folders)")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			folderID := request.GetString("folder_id", "")
			if folderID == "" {
				return sessionFolderText("Error: folder_id is required"), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			err := ctx.store.DeleteSessionFolder(timeoutCtx, folderID)
			if errors.Is(err, storage.ErrSessionFolderNotFound) {
				return sessionFolderText(fmt.Sprintf("No session folder with id %q", folderID)), nil
			}
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			return sessionFolderText(fmt.Sprintf("Deleted session folder `%s`; its sessions are now unfiled", folderID)), nil
		},
	)

	// move_session_to_folder — file/re-file a session into a folder.
	s.AddTool(
		mcp.NewTool("move_session_to_folder",
			mcp.WithDescription("File a session into a session folder, moving it out of any folder it was in before (a session lives in at most one folder). Identify the target by folder_id (exact) or folder_name (resolved, must be unique). Use remove_session_from_folder to unfile."),
			mcp.WithString("session_id", mcp.Required(), mcp.Description("Full session UUID (from search_sessions / list_session_folders)")),
			mcp.WithString("folder_id", mcp.Description("Target folder id (preferred; from list_session_folders)")),
			mcp.WithString("folder_name", mcp.Description("Target folder name; used only when folder_id is omitted, and must match exactly one folder")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			sessionID := request.GetString("session_id", "")
			if sessionID == "" {
				return sessionFolderText("Error: session_id is required"), nil
			}
			folderID := request.GetString("folder_id", "")
			folderName := request.GetString("folder_name", "")
			if folderID == "" && folderName == "" {
				return sessionFolderText("Error: provide folder_id or folder_name"), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			// Resolve a name to an id when no explicit id was given. An
			// explicit id is passed straight to storage, which validates
			// it, so the common path costs no extra query.
			targetName := ""
			if folderID == "" {
				folders, err := ctx.store.ListSessionFolders(timeoutCtx)
				if err != nil {
					return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
				}
				folderID, err = resolveSessionFolderByName(folders, folderName)
				if err != nil {
					return sessionFolderText("Error: " + err.Error()), nil
				}
				targetName = folderName
			}

			// name/cwd are left empty on purpose: storage keeps any
			// snapshot captured earlier rather than letting this call
			// erase it, and the sidebar resolves a live session's name
			// itself. See MongoStorage.AssignSessionFolder.
			err := ctx.store.AssignSessionFolder(timeoutCtx, sessionID, folderID, "", "")
			if errors.Is(err, storage.ErrSessionFolderNotFound) {
				return sessionFolderText(fmt.Sprintf("No session folder with id %q", folderID)), nil
			}
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			where := "`" + folderID + "`"
			if targetName != "" {
				where = fmt.Sprintf("%q (`%s`)", targetName, folderID)
			}
			return sessionFolderText(fmt.Sprintf("Moved session %s into folder %s", sessionID, where)), nil
		},
	)

	// remove_session_from_folder — unfile without deleting.
	s.AddTool(
		mcp.NewTool("remove_session_from_folder",
			mcp.WithDescription("Unfile a session from whatever folder holds it. The session and its transcript are untouched; it just leaves the folder. A no-op when the session is in no folder."),
			mcp.WithString("session_id", mcp.Required(), mcp.Description("Full session UUID to unfile")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ctx.store == nil {
				return sessionFolderText("Session folder storage not available"), nil
			}
			sessionID := request.GetString("session_id", "")
			if sessionID == "" {
				return sessionFolderText("Error: session_id is required"), nil
			}
			timeoutCtx, cancel := context.WithTimeout(reqCtx, 5*time.Second)
			defer cancel()

			if err := ctx.store.RemoveSessionFolder(timeoutCtx, sessionID); err != nil {
				return sessionFolderText(fmt.Sprintf("Error: %v", err)), nil
			}
			return sessionFolderText(fmt.Sprintf("Unfiled session %s from its folder", sessionID)), nil
		},
	)
}
