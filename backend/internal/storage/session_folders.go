package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

const (
	sessionFoldersCollection       = "session_folders"
	sessionFolderMembersCollection = "session_folder_members"
)

// ErrSessionFolderNotFound is returned when an operation names a folder
// that does not exist. Handlers turn it into a 404 so the sidebar can
// tell "you asked for a folder that is gone" apart from "the write
// failed", which is a 500 and worth a retry.
var ErrSessionFolderNotFound = errors.New("session folder not found")

// ListSessionFolders returns every folder, ordered by position.
func (s *MongoStorage) ListSessionFolders(ctx context.Context) ([]*models.SessionFolder, error) {
	opts := options.Find().SetSort(bson.D{{Key: "position", Value: 1}, {Key: "_id", Value: 1}})
	cursor, err := s.db.Collection(sessionFoldersCollection).Find(ctx, bson.M{}, opts)
	if err != nil {
		return nil, fmt.Errorf("list session folders: %w", err)
	}
	defer cursor.Close(ctx)

	folders := []*models.SessionFolder{}
	if err := cursor.All(ctx, &folders); err != nil {
		return nil, fmt.Errorf("decode session folders: %w", err)
	}
	return folders, nil
}

// ListSessionFolderMembers returns the session-id → folder-id map. The
// sidebar needs the whole map on every load anyway (it groups the list
// client-side), so this is one round trip rather than one per folder.
func (s *MongoStorage) ListSessionFolderMembers(ctx context.Context) (map[string]string, error) {
	cursor, err := s.db.Collection(sessionFolderMembersCollection).Find(ctx, bson.M{})
	if err != nil {
		return nil, fmt.Errorf("list session folder members: %w", err)
	}
	defer cursor.Close(ctx)

	var rows []models.SessionFolderMember
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("decode session folder members: %w", err)
	}
	members := make(map[string]string, len(rows))
	for _, r := range rows {
		members[r.SessionID] = r.FolderID
	}
	return members, nil
}

// CreateSessionFolder stores a new folder at the end of the order.
func (s *MongoStorage) CreateSessionFolder(ctx context.Context, name string) (*models.SessionFolder, error) {
	collection := s.db.Collection(sessionFoldersCollection)

	// Next position = highest + 1. A concurrent create could pick the
	// same number; that only affects display order among equals, which
	// the _id tiebreak in ListSessionFolders keeps deterministic.
	last := collection.FindOne(ctx, bson.M{}, options.FindOne().SetSort(bson.D{{Key: "position", Value: -1}}))
	position := 0
	var prev models.SessionFolder
	if err := last.Decode(&prev); err == nil {
		position = prev.Position + 1
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, fmt.Errorf("read last folder position: %w", err)
	}

	folder := &models.SessionFolder{
		ID:        uuid.NewString(),
		Name:      name,
		Position:  position,
		CreatedAt: time.Now(),
	}
	if _, err := collection.InsertOne(ctx, folder); err != nil {
		return nil, fmt.Errorf("create session folder: %w", err)
	}
	return folder, nil
}

// RenameSessionFolder changes a folder's name in place.
func (s *MongoStorage) RenameSessionFolder(ctx context.Context, folderID, name string) (*models.SessionFolder, error) {
	collection := s.db.Collection(sessionFoldersCollection)
	res, err := collection.UpdateOne(ctx, bson.M{"_id": folderID}, bson.M{"$set": bson.M{"name": name}})
	if err != nil {
		return nil, fmt.Errorf("rename session folder: %w", err)
	}
	if res.MatchedCount == 0 {
		return nil, ErrSessionFolderNotFound
	}

	var folder models.SessionFolder
	if err := collection.FindOne(ctx, bson.M{"_id": folderID}).Decode(&folder); err != nil {
		return nil, fmt.Errorf("read renamed folder: %w", err)
	}
	return &folder, nil
}

// DeleteSessionFolder removes a folder and every membership pointing at
// it. Leaving the memberships would strand sessions in a folder that no
// longer exists, and the sidebar would render an empty ghost section.
func (s *MongoStorage) DeleteSessionFolder(ctx context.Context, folderID string) error {
	res, err := s.db.Collection(sessionFoldersCollection).DeleteOne(ctx, bson.M{"_id": folderID})
	if err != nil {
		return fmt.Errorf("delete session folder: %w", err)
	}
	if res.DeletedCount == 0 {
		return ErrSessionFolderNotFound
	}
	if _, err := s.db.Collection(sessionFolderMembersCollection).DeleteMany(ctx, bson.M{"folder_id": folderID}); err != nil {
		return fmt.Errorf("delete memberships of folder %s: %w", folderID, err)
	}
	return nil
}

// AssignSessionFolder pins a session to a folder, replacing whatever
// folder it was in before (the session id is the document key).
func (s *MongoStorage) AssignSessionFolder(ctx context.Context, sessionID, folderID string) error {
	count, err := s.db.Collection(sessionFoldersCollection).CountDocuments(ctx, bson.M{"_id": folderID})
	if err != nil {
		return fmt.Errorf("check folder %s: %w", folderID, err)
	}
	if count == 0 {
		return ErrSessionFolderNotFound
	}

	member := models.SessionFolderMember{SessionID: sessionID, FolderID: folderID, AddedAt: time.Now()}
	_, err = s.db.Collection(sessionFolderMembersCollection).ReplaceOne(
		ctx, bson.M{"_id": sessionID}, member, options.Replace().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("assign session %s to folder %s: %w", sessionID, folderID, err)
	}
	return nil
}

// RemoveSessionFolder unpins a session. Removing a session that is in no
// folder is not an error: the sidebar offers "unpin" on rows whose state
// it may have polled a moment ago, and a 404 there would be noise.
func (s *MongoStorage) RemoveSessionFolder(ctx context.Context, sessionID string) error {
	if _, err := s.db.Collection(sessionFolderMembersCollection).DeleteOne(ctx, bson.M{"_id": sessionID}); err != nil {
		return fmt.Errorf("remove session %s from its folder: %w", sessionID, err)
	}
	return nil
}
