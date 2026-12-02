package storage

import (
	"context"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// Renaming or moving a folder must carry its whole subtree, not just the notes
// sitting directly in it. The reported data-loss bug listed only exact-folder
// notes and then deleted the subtree; MoveFolder (which the tools now delegate
// to) selects notes by a subtree prefix and rewrites them in place. This test
// pins that MoveFolder issues a subtree query and an in-place update for a note
// living in a SUBfolder, and never a delete on the notes collection.
func TestMoveFolder_CarriesSubtree(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("subfolder note is rewritten, not dropped", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}

		ns := mt.DB.Name()
		note1 := bson.D{{Key: "id", Value: "n1"}, {Key: "folder", Value: "A"}, {Key: "path", Value: "A/n1.md"}}
		note2 := bson.D{{Key: "id", Value: "n2"}, {Key: "folder", Value: "A/sub"}, {Key: "path", Value: "A/sub/n2.md"}}
		sub := bson.D{{Key: "path", Value: "A/sub"}}

		mt.AddMockResponses(
			// GetFolder("A"): empty -> ErrNoDocuments -> system check skipped.
			mtest.CreateCursorResponse(0, ns+".folders", mtest.FirstBatch),
			// CountDocuments(dest "B") == 0, CountDocuments(src "A") == 1.
			mtest.CreateCursorResponse(1, ns+".folders", mtest.FirstBatch, bson.D{{Key: "n", Value: int32(0)}}),
			mtest.CreateCursorResponse(1, ns+".folders", mtest.FirstBatch, bson.D{{Key: "n", Value: int32(1)}}),
			// Find notes in the subtree -> two notes (direct + subfolder).
			mtest.CreateCursorResponse(0, ns+".notes", mtest.FirstBatch, note1, note2),
			// UpdateOne for each note, then the folder doc.
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
			// Find subfolders -> one, then UpdateOne for it.
			mtest.CreateCursorResponse(0, ns+".folders", mtest.FirstBatch, sub),
			mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)}),
		)

		if err := s.MoveFolder(context.Background(), "A", "B"); err != nil {
			t.Fatalf("MoveFolder returned error: %v", err)
		}

		var notesFind string
		updatedN2 := false
		deletedNotes := false
		for {
			ev := mt.GetStartedEvent()
			if ev == nil {
				break
			}
			cmd := ev.Command.String()
			switch ev.CommandName {
			case "find":
				if strings.Contains(cmd, "notes") {
					notesFind = cmd
				}
			case "update":
				if strings.Contains(cmd, "n2") && strings.Contains(cmd, "B/sub") {
					updatedN2 = true
				}
			case "delete":
				if strings.Contains(cmd, "notes") {
					deletedNotes = true
				}
			}
		}

		if notesFind == "" || !strings.Contains(notesFind, "$regex") {
			t.Errorf("notes were not queried by subtree prefix; find command was %q", notesFind)
		}
		if !updatedN2 {
			t.Error("subfolder note n2 was not rewritten to the new prefix B/sub")
		}
		if deletedNotes {
			t.Error("notes collection received a delete during a folder move")
		}
	})
}
