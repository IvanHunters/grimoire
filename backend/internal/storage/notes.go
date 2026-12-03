package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/ivanohotnikov/markdown-editor/internal/index"
	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const notesCollection = "notes"

// ErrNoteNotFound is returned (wrapped) when no note matches the id or path, so
// callers can tell "no such note" from an infrastructure failure with
// errors.Is instead of mapping every error to a 404.
var ErrNoteNotFound = errors.New("note not found")

// MongoStorage implements Storage interface using MongoDB
type MongoStorage struct {
	db        *mongo.Database
	tagsIndex *index.TagsIndex
	logger    *slog.Logger
}

// NewMongoStorage creates a new MongoDB storage
func NewMongoStorage(db *mongo.Database) *MongoStorage {
	return &MongoStorage{
		db:        db,
		tagsIndex: index.NewTagsIndex(),
		logger:    slog.Default(),
	}
}

// BuildTagsIndex builds the in-memory tags index from all notes
func (s *MongoStorage) BuildTagsIndex(ctx context.Context) error {
	notes, err := s.ListNotes(ctx, "")
	if err != nil {
		return fmt.Errorf("failed to list notes for index: %w", err)
	}

	s.tagsIndex.Build(notes)
	s.logger.Info("Tags index built", "notes_count", len(notes), "tags_count", len(s.tagsIndex.GetAllTags()))
	return nil
}

// ListNotes retrieves all notes, optionally filtered by folder
func (s *MongoStorage) ListNotes(ctx context.Context, folder string) ([]*models.Note, error) {
	collection := s.db.Collection(notesCollection)

	filter := bson.M{}
	if folder != "" {
		filter["folder"] = folder
	}

	opts := options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}})

	cursor, err := collection.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to list notes: %w", err)
	}
	defer cursor.Close(ctx)

	var notes []*models.Note
	if err := cursor.All(ctx, &notes); err != nil {
		return nil, fmt.Errorf("failed to decode notes: %w", err)
	}

	return notes, nil
}

// GetNote retrieves a note by ID
func (s *MongoStorage) GetNote(ctx context.Context, id string) (*models.Note, error) {
	collection := s.db.Collection(notesCollection)

	var note models.Note
	err := collection.FindOne(ctx, bson.M{"id": id}).Decode(&note)
	if err == mongo.ErrNoDocuments {
		return nil, fmt.Errorf("%w: %s", ErrNoteNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get note: %w", err)
	}

	return &note, nil
}

// GetNoteByPath retrieves a note by path
func (s *MongoStorage) GetNoteByPath(ctx context.Context, path string) (*models.Note, error) {
	collection := s.db.Collection(notesCollection)

	var note models.Note
	err := collection.FindOne(ctx, bson.M{"path": path}).Decode(&note)
	if err == mongo.ErrNoDocuments {
		return nil, fmt.Errorf("%w: %s", ErrNoteNotFound, path)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get note by path: %w", err)
	}

	return &note, nil
}

// CreateNote creates a new note
func (s *MongoStorage) CreateNote(ctx context.Context, note *models.Note) error {
	collection := s.db.Collection(notesCollection)

	note.CreatedAt = time.Now()
	note.UpdatedAt = time.Now()

	// Parse wikilinks from content
	note.OutgoingLinks = parseWikilinks(note.Content, note.ID)

	_, err := collection.InsertOne(ctx, note)
	if err != nil {
		return fmt.Errorf("failed to create note: %w", err)
	}

	// Update tags index
	s.tagsIndex.AddNote(note)

	// A new note has no previous links, so every outgoing link is new: add
	// this note to each target's backlinks. UpdateBacklinks cannot be used
	// here because the note is already stored with its new outgoing_links, so
	// it would read them back as "previous" and compute an empty diff.
	if err := s.applyBacklinkDiff(ctx, note.ID, nil, note.OutgoingLinks); err != nil {
		return fmt.Errorf("failed to update backlinks: %w", err)
	}

	return nil
}

// UpdateNote updates an existing note
func (s *MongoStorage) UpdateNote(ctx context.Context, note *models.Note) error {
	collection := s.db.Collection(notesCollection)

	note.UpdatedAt = time.Now()

	// Parse wikilinks from content
	note.OutgoingLinks = parseWikilinks(note.Content, note.ID)

	// Capture the links the note had BEFORE this write. Diffing against the
	// new set after the update would compare the new links to themselves and
	// leave every target's backlinks untouched.
	var previousLinks []string
	if existing, gerr := s.GetNote(ctx, note.ID); gerr == nil {
		previousLinks = existing.OutgoingLinks
	}

	update := bson.M{
		"$set": bson.M{
			"title":          note.Title,
			"path":           note.Path,
			"folder":         note.Folder,
			"content":        note.Content,
			"type":           note.Type,
			"project_path":   note.ProjectPath,
			"tags":           note.Tags,
			"updated_at":     note.UpdatedAt,
			"outgoing_links": note.OutgoingLinks,
		},
	}

	result, err := collection.UpdateOne(ctx, bson.M{"id": note.ID}, update)
	if err != nil {
		return fmt.Errorf("failed to update note: %w", err)
	}
	if result.MatchedCount == 0 {
		return fmt.Errorf("note not found: %s", note.ID)
	}

	// Update tags index
	s.tagsIndex.AddNote(note)

	// Update backlinks for linked notes, diffing the new set against the
	// links captured before the update above.
	if err := s.applyBacklinkDiff(ctx, note.ID, previousLinks, note.OutgoingLinks); err != nil {
		return fmt.Errorf("failed to update backlinks: %w", err)
	}

	return nil
}

// DeleteNote deletes a note by ID
func (s *MongoStorage) DeleteNote(ctx context.Context, id string) error {
	collection := s.db.Collection(notesCollection)

	result, err := collection.DeleteOne(ctx, bson.M{"id": id})
	if err != nil {
		return fmt.Errorf("failed to delete note: %w", err)
	}
	if result.DeletedCount == 0 {
		return fmt.Errorf("note not found: %s", id)
	}

	// Remove from tags index
	s.tagsIndex.RemoveNote(id)

	// Remove this note from backlinks of all notes it linked to
	if err := s.UpdateBacklinks(ctx, id, []string{}); err != nil {
		return fmt.Errorf("failed to update backlinks after deletion: %w", err)
	}

	// Remove this note from backlinks of all notes that linked to it
	_, err = collection.UpdateMany(
		ctx,
		bson.M{"backlinks": id},
		bson.M{"$pull": bson.M{"backlinks": id}},
	)
	if err != nil {
		return fmt.Errorf("failed to remove from other notes' backlinks: %w", err)
	}

	return nil
}

// SearchNotes performs full-text search on notes, ranked by relevance.
// limit <= 0 defaults to 20. MongoDB text score already boosts title matches.
func (s *MongoStorage) SearchNotes(ctx context.Context, query string, limit int) ([]*models.Note, error) {
	if limit <= 0 {
		limit = 20
	}

	collection := s.db.Collection(notesCollection)

	filter := bson.M{
		"$text": bson.M{"$search": query},
	}

	opts := options.Find().
		SetProjection(bson.M{"score": bson.M{"$meta": "textScore"}}).
		SetSort(bson.D{{Key: "score", Value: bson.M{"$meta": "textScore"}}}).
		SetLimit(int64(limit))

	cursor, err := collection.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to search notes: %w", err)
	}
	defer cursor.Close(ctx)

	var notes []*models.Note
	if err := cursor.All(ctx, &notes); err != nil {
		return nil, fmt.Errorf("failed to decode search results: %w", err)
	}

	return notes, nil
}

// ListNotesMeta returns notes without content field — fast for listing/summary.
// When recursive=true, includes all notes in subfolders.
func (s *MongoStorage) ListNotesMeta(ctx context.Context, folder string, recursive bool) ([]*models.Note, error) {
	collection := s.db.Collection(notesCollection)

	filter := bson.M{}
	if folder != "" {
		if recursive {
			pattern := "^" + regexp.QuoteMeta(folder) + "(/|$)"
			filter["folder"] = bson.M{"$regex": pattern}
		} else {
			filter["folder"] = folder
		}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: -1}}).
		SetProjection(bson.M{"content": 0})

	cursor, err := collection.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to list notes meta: %w", err)
	}
	defer cursor.Close(ctx)

	var notes []*models.Note
	if err := cursor.All(ctx, &notes); err != nil {
		return nil, fmt.Errorf("failed to decode notes meta: %w", err)
	}

	return notes, nil
}

// SearchNotesInFolder performs full-text search scoped to a folder (and optionally subfolders).
func (s *MongoStorage) SearchNotesInFolder(ctx context.Context, query string, folder string, recursive bool, limit int) ([]*models.Note, error) {
	if limit <= 0 {
		limit = 20
	}

	collection := s.db.Collection(notesCollection)

	filter := bson.M{"$text": bson.M{"$search": query}}
	if folder != "" {
		if recursive {
			pattern := "^" + regexp.QuoteMeta(folder) + "(/|$)"
			filter["folder"] = bson.M{"$regex": pattern}
		} else {
			filter["folder"] = folder
		}
	}

	opts := options.Find().
		SetProjection(bson.M{"score": bson.M{"$meta": "textScore"}}).
		SetSort(bson.D{{Key: "score", Value: bson.M{"$meta": "textScore"}}}).
		SetLimit(int64(limit))

	cursor, err := collection.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to search notes in folder: %w", err)
	}
	defer cursor.Close(ctx)

	var notes []*models.Note
	if err := cursor.All(ctx, &notes); err != nil {
		return nil, fmt.Errorf("failed to decode search results: %w", err)
	}

	return notes, nil
}

// BulkUpdateTags adds and/or removes tags from all notes matching the given filter.
// Returns number of modified notes.
func (s *MongoStorage) BulkUpdateTags(ctx context.Context, filter bson.M, addTags []string, removeTags []string) (int, error) {
	collection := s.db.Collection(notesCollection)

	modified := 0

	if len(addTags) > 0 {
		res, err := collection.UpdateMany(ctx, filter, bson.M{
			"$addToSet": bson.M{"tags": bson.M{"$each": addTags}},
		})
		if err != nil {
			return modified, fmt.Errorf("failed to add tags: %w", err)
		}
		modified += int(res.ModifiedCount)
	}

	if len(removeTags) > 0 {
		res, err := collection.UpdateMany(ctx, filter, bson.M{
			"$pull": bson.M{"tags": bson.M{"$in": removeTags}},
		})
		if err != nil {
			return modified, fmt.Errorf("failed to remove tags: %w", err)
		}
		modified += int(res.ModifiedCount)
	}

	// Rebuild in-memory tags index
	if err := s.BuildTagsIndex(ctx); err != nil {
		s.logger.Error("failed to rebuild tags index after bulk update", slog.Any("error", err))
	}

	return modified, nil
}

// SearchByTags performs fast in-memory search by tags
func (s *MongoStorage) SearchByTags(tags []string, limit int) []*models.Note {
	return s.tagsIndex.SearchByTags(tags, limit)
}

// GetAllTags returns all unique tags with usage counts
func (s *MongoStorage) GetAllTags() map[string]int {
	return s.tagsIndex.GetAllTags()
}

// UpdateBacklinks updates backlinks for notes that are referenced
func (s *MongoStorage) UpdateBacklinks(ctx context.Context, noteID string, outgoingLinks []string) error {
	// Get current note to find previous outgoing links
	currentNote, err := s.GetNote(ctx, noteID)
	if err != nil {
		// If note doesn't exist yet (during creation), skip getting previous
		// links; any other error is real and must surface.
		if !errors.Is(err, ErrNoteNotFound) {
			return err
		}
	}

	var previousLinks []string
	if currentNote != nil {
		previousLinks = currentNote.OutgoingLinks
	}

	return s.applyBacklinkDiff(ctx, noteID, previousLinks, outgoingLinks)
}

// applyBacklinkDiff adds noteID to the backlinks of every target in
// outgoingLinks that was not in previousLinks, and removes it from every
// target that was dropped. The caller passes previousLinks explicitly so the
// diff is taken against the note's state BEFORE its own outgoing_links were
// written: reading them back from the just-written note would compare the new
// set to itself and never touch a single target's backlinks.
func (s *MongoStorage) applyBacklinkDiff(ctx context.Context, noteID string, previousLinks, outgoingLinks []string) error {
	collection := s.db.Collection(notesCollection)

	removedLinks := difference(previousLinks, outgoingLinks)
	addedLinks := difference(outgoingLinks, previousLinks)

	if len(removedLinks) > 0 {
		if _, err := collection.UpdateMany(
			ctx,
			bson.M{"id": bson.M{"$in": removedLinks}},
			bson.M{"$pull": bson.M{"backlinks": noteID}},
		); err != nil {
			return fmt.Errorf("failed to remove backlinks: %w", err)
		}
	}

	if len(addedLinks) > 0 {
		if _, err := collection.UpdateMany(
			ctx,
			bson.M{"id": bson.M{"$in": addedLinks}},
			bson.M{"$addToSet": bson.M{"backlinks": noteID}},
		); err != nil {
			return fmt.Errorf("failed to add backlinks: %w", err)
		}
	}

	return nil
}

// parseWikilinks extracts wikilinks from markdown content
// Format: [[note-title]] or [[note-title|alias]]
func parseWikilinks(content string, currentNoteID string) []string {
	re := regexp.MustCompile(`\[\[([^\]|]+)(?:\|([^\]]+))?\]\]`)
	matches := re.FindAllStringSubmatch(content, -1)

	links := make(map[string]bool) // Use map to deduplicate
	for _, match := range matches {
		if len(match) > 1 {
			targetTitle := match[1]
			// TODO: resolve title to note ID (requires lookup by title)
			// For now, store the title as-is
			if targetTitle != "" && targetTitle != currentNoteID {
				links[targetTitle] = true
			}
		}
	}

	result := make([]string, 0, len(links))
	for link := range links {
		result = append(result, link)
	}

	return result
}

// difference returns elements in a that are not in b
func difference(a, b []string) []string {
	mb := make(map[string]bool, len(b))
	for _, x := range b {
		mb[x] = true
	}

	var diff []string
	for _, x := range a {
		if !mb[x] {
			diff = append(diff, x)
		}
	}

	return diff
}

// EnsureIndexes creates required MongoDB indexes
func (s *MongoStorage) EnsureIndexes(ctx context.Context) error {
	collection := s.db.Collection(notesCollection)

	indexes := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "path", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "id", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
		{
			Keys: bson.D{{Key: "folder", Value: 1}},
		},
		{
			Keys: bson.D{{Key: "updated_at", Value: -1}},
		},
		{
			Keys: bson.D{{Key: "tags", Value: 1}}, // multikey index for array
		},
		{
			Keys: bson.D{
				{Key: "title", Value: "text"},
				{Key: "content", Value: "text"},
			},
		},
	}

	_, err := collection.Indexes().CreateMany(ctx, indexes)
	if err != nil {
		return fmt.Errorf("failed to create indexes: %w", err)
	}

	return nil
}
