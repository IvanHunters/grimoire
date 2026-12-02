package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/index"
	"github.com/ivanohotnikov/markdown-editor/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func newStore(mt *mtest.T) *MongoStorage {
	return &MongoStorage{db: mt.DB, tagsIndex: index.NewTagsIndex()}
}

func updateCommands(mt *mtest.T) []string {
	var cmds []string
	for {
		ev := mt.GetStartedEvent()
		if ev == nil {
			break
		}
		if ev.CommandName == "update" {
			cmds = append(cmds, ev.Command.String())
		}
	}
	return cmds
}

func anyContains(cmds []string, subs ...string) bool {
	for _, c := range cmds {
		all := true
		for _, s := range subs {
			if !strings.Contains(c, s) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// A note created with a wikilink must add itself to the target's backlinks.
// The bug ran UpdateBacklinks after InsertOne, so it read the just-stored
// links back as "previous", diffed them to nothing, and wrote no backlink.
func TestCreateNote_WritesBacklinks(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("create adds backlink to target", func(mt *mtest.T) {
		s := newStore(mt)
		mt.AddMockResponses(
			mtest.CreateSuccessResponse(), // InsertOne
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}), // $addToSet
		)
		note := &models.Note{ID: "n1", Path: "n1.md", Title: "n1", Content: "see [[foo]]"}
		if err := s.CreateNote(context.Background(), note); err != nil {
			t.Fatalf("CreateNote: %v", err)
		}
		cmds := updateCommands(mt)
		if !anyContains(cmds, "$addToSet", "backlinks", "foo", "n1") {
			t.Errorf("expected an $addToSet of n1 onto foo's backlinks, got update commands: %v", cmds)
		}
	})
}

// Editing a note's wikilinks must diff the new links against the links it had
// before the write: drop the old target's backlink, add the new one. The bug
// wrote the new links first, then read them back as "previous", so neither
// side of the diff fired.
func TestUpdateNote_DiffsBacklinksAgainstPrevious(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("update pulls old target and adds new", func(mt *mtest.T) {
		s := newStore(mt)
		ns := mt.DB.Name()
		existing := bson.D{{Key: "id", Value: "n1"}, {Key: "outgoing_links", Value: bson.A{"old"}}}
		mt.AddMockResponses(
			// GetNote(n1) -> previous links ["old"].
			mtest.CreateCursorResponse(0, ns+".notes", mtest.FirstBatch, existing),
			// UpdateOne of the note itself.
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
			// $pull old, then $addToSet new.
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
		)
		note := &models.Note{ID: "n1", Path: "n1.md", Title: "n1", Content: "now [[new]]"}
		if err := s.UpdateNote(context.Background(), note); err != nil {
			t.Fatalf("UpdateNote: %v", err)
		}
		cmds := updateCommands(mt)
		if !anyContains(cmds, "$pull", "backlinks", "old") {
			t.Errorf("expected a $pull of n1 from old's backlinks, got: %v", cmds)
		}
		if !anyContains(cmds, "$addToSet", "backlinks", "new") {
			t.Errorf("expected an $addToSet of n1 onto new's backlinks, got: %v", cmds)
		}
	})
}
