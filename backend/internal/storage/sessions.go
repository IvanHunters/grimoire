package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const sessionsCollection = "sessions"

// nameOverrideCacheTTL is the lifetime of the in-memory ListNameOverrides
// result. Sidebar polling + every GetOrCreate/GetOrResume hits this
// function, so without a cache it's a Mongo collection scan per few
// hundred ms. Invalidated by UpsertSessionName / UpdateSessionName so
// renames remain instant.
const nameOverrideCacheTTL = 5 * time.Second

// SessionStorage handles session persistence
type SessionStorage struct {
	db *mongo.Database

	overlayMu     sync.RWMutex
	overlayCache  map[string]string
	overlayLoaded time.Time
}

// NewSessionStorage creates a new session storage
func NewSessionStorage(db *mongo.Database) *SessionStorage {
	return &SessionStorage{db: db}
}

// invalidateOverlay forces the next ListNameOverrides call to refresh
// from Mongo. Called from name-write paths so a rename shows up
// immediately in the sidebar instead of after up-to-TTL latency.
func (s *SessionStorage) invalidateOverlay() {
	s.overlayMu.Lock()
	s.overlayCache = nil
	s.overlayLoaded = time.Time{}
	s.overlayMu.Unlock()
}

// SaveSession saves or updates a session in MongoDB.
//
// It UPDATES the fields it owns instead of replacing the document.
// Replacing dropped every field the struct does not carry — notably the
// transcript pointer, which is written by a different path — so each
// save silently unlinked a session from its history, and the pointer
// was then refilled with whichever worker happened to be starting. That
// is why restored links kept breaking again after a page reload.
func (s *SessionStorage) SaveSession(ctx context.Context, session *models.ClaudeSession) error {
	collection := s.db.Collection(sessionsCollection)

	session.UpdatedAt = time.Now()

	set := bson.M{
		"name":           session.Name,
		"dangerous_mode": session.DangerousMode,
		"working_dir":    session.WorkingDir,
		"status":         session.Status,
		"messages":       session.Messages,
		"updated_at":     session.UpdatedAt,
		"last_activity":  session.LastActivity,
	}
	if session.MCPConfigPath != "" {
		set["mcp_config_path"] = session.MCPConfigPath
	}
	if session.Notes != "" {
		set["notes"] = session.Notes
	}
	if session.DaemonUUID != "" {
		set["daemon_uuid"] = session.DaemonUUID
	}

	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": session.ID},
		bson.M{
			"$set":         set,
			"$setOnInsert": bson.M{"created_at": session.CreatedAt},
		},
		options.Update().SetUpsert(true),
	)

	return err
}

// GetSession retrieves a session by ID
func (s *SessionStorage) GetSession(ctx context.Context, sessionID string) (*models.ClaudeSession, error) {
	collection := s.db.Collection(sessionsCollection)

	var session models.ClaudeSession
	err := collection.FindOne(ctx, bson.M{"_id": sessionID}).Decode(&session)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, nil
		}
		return nil, err
	}

	return &session, nil
}

// ListActiveSessions returns all active sessions
func (s *SessionStorage) ListActiveSessions(ctx context.Context) ([]*models.ClaudeSession, error) {
	collection := s.db.Collection(sessionsCollection)

	cursor, err := collection.Find(ctx, bson.M{"status": "active"})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var sessions []*models.ClaudeSession
	if err := cursor.All(ctx, &sessions); err != nil {
		return nil, err
	}

	return sessions, nil
}

// UpdateSessionStatus updates session status
func (s *SessionStorage) UpdateSessionStatus(ctx context.Context, sessionID string, status string) error {
	collection := s.db.Collection(sessionsCollection)

	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{
			"$set": bson.M{
				"status":        status,
				"updated_at":    time.Now(),
				"last_activity": time.Now(),
			},
		},
	)

	return err
}

// UpdateSessionActivity updates last activity timestamp
func (s *SessionStorage) UpdateSessionActivity(ctx context.Context, sessionID string) error {
	collection := s.db.Collection(sessionsCollection)

	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{
			"$set": bson.M{
				"last_activity": time.Now(),
				"updated_at":    time.Now(),
			},
		},
	)

	return err
}

// UpdateSessionName updates session name. Requires the session to
// already exist in Mongo — use UpsertSessionName if you want to rename
// a historical session that only has a JSONL transcript on disk.
func (s *SessionStorage) UpdateSessionName(ctx context.Context, sessionID string, name string) error {
	collection := s.db.Collection(sessionsCollection)

	res, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{
			"$set": bson.M{
				"name":       name,
				"updated_at": time.Now(),
			},
		},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return fmt.Errorf("session not found in database: %s", sessionID)
	}
	s.invalidateOverlay()

	return nil
}

// UpsertSessionName sets the display name for a session, inserting a
// minimal record if it doesn't exist yet. This is how we rename
// historical sessions — they live only as JSONL on disk, but we keep
// the name override in Mongo so list/search queries can surface the
// user's preferred title.
func (s *SessionStorage) UpsertSessionName(ctx context.Context, sessionID string, name string) error {
	collection := s.db.Collection(sessionsCollection)
	opts := options.Update().SetUpsert(true)

	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{
			"$set": bson.M{
				"name":       name,
				"updated_at": time.Now(),
			},
			"$setOnInsert": bson.M{
				"created_at": time.Now(),
				"status":     "historical",
			},
		},
		opts,
	)
	if err == nil {
		s.invalidateOverlay()
	}
	return err
}

// EnsureSessionName sets a display name for a session WITHOUT ever
// clobbering an existing, different name. It is the safe variant of
// UpsertSessionName for writes keyed by a daemon UUID that may have
// drifted onto another session's record: if that record already carries
// a real name (e.g. a user-renamed "КТЖ"), a stray write from a
// different session must NOT overwrite it — that cross-contamination is
// how unrelated sessions all ended up labelled "qosi".
//
// Behaviour:
//   - record absent      → insert it with this name
//   - record has no name  → fill in this name
//   - record has a name   → leave it untouched
func (s *SessionStorage) EnsureSessionName(ctx context.Context, sessionID string, name string) error {
	collection := s.db.Collection(sessionsCollection)

	// 1. Insert the record with the name if it doesn't exist yet. On an
	// existing record $setOnInsert is a no-op, so a real name is safe.
	if _, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{"$setOnInsert": bson.M{
			"name":       name,
			"created_at": time.Now(),
			"updated_at": time.Now(),
			"status":     "historical",
		}},
		options.Update().SetUpsert(true),
	); err != nil {
		return err
	}

	// 2. Fill the name only where it is still empty/missing — never
	// overwrite a name another session (or the user) already set.
	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID, "$or": []bson.M{
			{"name": bson.M{"$exists": false}},
			{"name": ""},
		}},
		bson.M{"$set": bson.M{"name": name, "updated_at": time.Now()}},
	)
	if err == nil {
		s.invalidateOverlay()
	}
	return err
}

// ListNameOverrides returns the map of sessionId → user-chosen display
// name from Mongo. Used as an overlay when listing sessions so renames
// stick across daemon restarts and survive even if the JSONL ai-title
// says something else.
//
// Cached in-memory with nameOverrideCacheTTL. Renames invalidate via
// UpsertSessionName / UpdateSessionName so the user sees their change
// instantly rather than waiting for TTL to expire.
func (s *SessionStorage) ListNameOverrides(ctx context.Context) (map[string]string, error) {
	s.overlayMu.RLock()
	if s.overlayCache != nil && time.Since(s.overlayLoaded) < nameOverrideCacheTTL {
		// Copy under RLock; map is treated as read-only by callers but
		// we don't want them to mutate our cache by reference.
		out := make(map[string]string, len(s.overlayCache))
		for k, v := range s.overlayCache {
			out[k] = v
		}
		s.overlayMu.RUnlock()
		return out, nil
	}
	s.overlayMu.RUnlock()

	// Cache miss / expired — fetch from Mongo. Hold Lock around the
	// final store so concurrent readers see consistent state.
	collection := s.db.Collection(sessionsCollection)
	cur, err := collection.Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"_id": 1, "name": 1}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	fresh := make(map[string]string)
	for cur.Next(ctx) {
		var row struct {
			ID   string `bson:"_id"`
			Name string `bson:"name"`
		}
		if err := cur.Decode(&row); err != nil {
			continue
		}
		// Skip generic / auto-assigned names that were stored as
		// defaults by our handler (not explicit user renames). These
		// would otherwise blanket-override the JSONL ai-title with
		// "Terminal Session" or "grimoire-*" tokens, hiding the real
		// session topic in list views.
		if row.Name == "" ||
			row.Name == "Terminal Session" ||
			row.Name == "(unnamed)" ||
			strings.HasPrefix(row.Name, "grimoire-") {
			continue
		}
		fresh[row.ID] = row.Name
	}
	s.overlayMu.Lock()
	s.overlayCache = fresh
	s.overlayLoaded = time.Now()
	s.overlayMu.Unlock()

	// Return a defensive copy so callers can't mutate the cache.
	out := make(map[string]string, len(fresh))
	for k, v := range fresh {
		out[k] = v
	}
	return out, nil
}

// UpdateSessionMessages updates session messages
func (s *SessionStorage) UpdateSessionMessages(ctx context.Context, sessionID string, messages []models.ClaudeMessage) error {
	collection := s.db.Collection(sessionsCollection)

	_, err := collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID},
		bson.M{
			"$set": bson.M{
				"messages":      messages,
				"last_activity": time.Now(),
				"updated_at":    time.Now(),
			},
		},
	)

	return err
}

// DeleteSession removes a session from MongoDB
func (s *SessionStorage) DeleteSession(ctx context.Context, sessionID string) error {
	collection := s.db.Collection(sessionsCollection)

	_, err := collection.DeleteOne(ctx, bson.M{"_id": sessionID})
	return err
}

// CreateSessionsIndexes creates indexes for sessions collection
func (s *SessionStorage) CreateSessionsIndexes(ctx context.Context) error {
	collection := s.db.Collection(sessionsCollection)

	indexes := []mongo.IndexModel{
		{
			Keys: bson.D{{Key: "status", Value: 1}},
		},
		{
			Keys: bson.D{{Key: "last_activity", Value: -1}},
		},
		{
			Keys: bson.D{{Key: "created_at", Value: -1}},
		},
	}

	_, err := collection.Indexes().CreateMany(ctx, indexes)
	return err
}

// UpsertSessionDaemonUUID records which worker uuid a session's
// transcript is written under.
//
// A quick terminal is addressed by a `global-*` handle, but claude names
// its JSONL after the worker's own uuid. Until this write, the mapping
// lived only in the manager's memory, so stopping the worker — or
// restarting the backend — severed it for good: the transcript stayed on
// disk while nothing could say which session it belonged to, and opening
// that session started an empty one over it.
//
// Only the mapping is written. The name is set by a different path at a
// different time, and merging the two writes is how one session's title
// once ended up on another's record.
func (s *SessionStorage) UpsertSessionDaemonUUID(ctx context.Context, sessionID, daemonUUID string) error {
	if sessionID == "" || daemonUUID == "" || sessionID == daemonUUID {
		// Nothing to map: a session addressed by its own uuid needs no
		// indirection, and writing one would only invite drift.
		return nil
	}

	collection := s.db.Collection(sessionsCollection)

	// A resumed or forked session's worker uuid points at the transcript
	// it CAME FROM, and that file usually belongs to a session of its
	// own. Claiming it here is not a mapping but a redirect onto someone
	// else's conversation: several stopped rows then open the same
	// history, one of them possibly belonging to a session still
	// running. A transcript that is already some session's own id is
	// therefore never adopted.
	owned, err := collection.CountDocuments(ctx, bson.M{"_id": daemonUUID})
	if err != nil {
		return fmt.Errorf("check transcript owner %s: %w", daemonUUID, err)
	}
	if owned > 0 {
		return nil
	}
	// FILL, never overwrite. This is a record of where the session's
	// history is, not a cache of the last worker seen: if a click
	// accidentally spawns a fresh worker, letting its uuid replace the
	// pointer makes the real transcript unreachable and the row opens
	// blank again — which is exactly how a set of already-restored links
	// was lost once. A pointer is replaced only by RemoveSessionDaemonUUID.
	_, err = collection.UpdateOne(
		ctx,
		bson.M{"_id": sessionID, "$or": []bson.M{
			{"daemon_uuid": bson.M{"$exists": false}},
			{"daemon_uuid": ""},
		}},
		bson.M{
			"$set":         bson.M{"daemon_uuid": daemonUUID, "updated_at": time.Now()},
			"$setOnInsert": bson.M{"created_at": time.Now()},
		},
		options.Update().SetUpsert(true),
	)
	if mongo.IsDuplicateKeyError(err) {
		// The upsert raced a record that already has a pointer; that
		// pointer is the one to keep, so this is success, not failure.
		return nil
	}
	if err != nil {
		return fmt.Errorf("record daemon uuid for %s: %w", sessionID, err)
	}
	return nil
}

// RemoveSessionDaemonUUID clears the pointer, for when it is known to be
// wrong. Writing a new one over an existing pointer is refused, so this
// is the only way to change it.
func (s *SessionStorage) RemoveSessionDaemonUUID(ctx context.Context, sessionID string) error {
	_, err := s.db.Collection(sessionsCollection).UpdateOne(
		ctx, bson.M{"_id": sessionID}, bson.M{"$unset": bson.M{"daemon_uuid": ""}})
	if err != nil {
		return fmt.Errorf("clear daemon uuid for %s: %w", sessionID, err)
	}
	return nil
}

// GetSessionDaemonUUID returns the worker uuid recorded for a session,
// or "" when none was — which is the normal case for a session that is
// addressed by its own uuid already.
func (s *SessionStorage) GetSessionDaemonUUID(ctx context.Context, sessionID string) (string, error) {
	var doc struct {
		DaemonUUID string `bson:"daemon_uuid"`
	}
	err := s.db.Collection(sessionsCollection).FindOne(ctx, bson.M{"_id": sessionID}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read daemon uuid for %s: %w", sessionID, err)
	}
	return doc.DaemonUUID, nil
}
