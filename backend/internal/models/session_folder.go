package models

import "time"

// SessionFolder is a user-made grouping for Claude sessions, shown in the
// sidebar alongside the status tiers (ждёт / в работе / готово). Unlike
// those tiers, which the daemon derives from a worker's live state, a
// folder is chosen by hand and never changes on its own.
type SessionFolder struct {
	ID   string `json:"id" bson:"_id"`
	Name string `json:"name" bson:"name"`
	// Position orders the folder chips in the sidebar. Assigned on
	// create as "last + 1" so new folders land at the end.
	Position  int       `json:"position" bson:"position"`
	CreatedAt time.Time `json:"createdAt" bson:"created_at"`
}

// SessionFolderMember pins one session to one folder. The session id is
// the document _id, so the "a session is in at most one folder" rule is
// enforced by the primary key rather than by application code: assigning
// a session to a second folder replaces the row instead of adding one.
//
// Name and Cwd are a snapshot taken when the session was filed, not a
// cache of a value that can be re-read later. A session killed before it
// writes a transcript disappears from every listing the sidebar has —
// live, by-project and the archive shelf — and then the folder holds the
// only remaining record of what the user put there.
type SessionFolderMember struct {
	SessionID string `json:"sessionId" bson:"_id"`
	FolderID  string `json:"folderId" bson:"folder_id"`
	Name      string `json:"name,omitempty" bson:"name,omitempty"`
	// DaemonUUID is where this session's transcript lives when that
	// differs from its id. The sidebar needs it up front, not on click:
	// a row whose worker runs under this uuid is a LIVE session, and
	// without it such a row is drawn as stopped.
	DaemonUUID string    `json:"daemonUuid,omitempty" bson:"-"`
	Cwd        string    `json:"cwd,omitempty" bson:"cwd,omitempty"`
	AddedAt    time.Time `json:"addedAt" bson:"added_at"`
}
