package storage

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// A missing row must surface as a sentinel so a handler can answer 404, while a
// real database failure must NOT look like "not found" (it is a 500). Before
// the fix GetTask/GetProject returned a bare fmt.Errorf, so errors.Is was
// always false and callers could not tell the two apart.
func TestGetNotFoundSentinels(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("missing rows wrap their sentinel", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		ns := mt.DB.Name()
		empty := func() { mt.AddMockResponses(mtest.CreateCursorResponse(0, ns+".c", mtest.FirstBatch)) }

		empty()
		if _, err := s.GetNote(context.Background(), "x"); !errors.Is(err, ErrNoteNotFound) {
			t.Errorf("GetNote: got %v, want ErrNoteNotFound", err)
		}
		empty()
		if _, err := s.GetTask(context.Background(), "x"); !errors.Is(err, ErrTaskNotFound) {
			t.Errorf("GetTask: got %v, want ErrTaskNotFound", err)
		}
		empty()
		if _, err := s.GetProject(context.Background(), "x"); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("GetProject: got %v, want ErrProjectNotFound", err)
		}
		empty()
		if _, err := s.GetFolder(context.Background(), "x"); !errors.Is(err, ErrFolderNotFound) {
			t.Errorf("GetFolder: got %v, want ErrFolderNotFound", err)
		}
	})

	mt.Run("a database error is not a not-found", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		mt.AddMockResponses(mtest.CreateCommandErrorResponse(mtest.CommandError{
			Code: 11600, Name: "InterruptedAtShutdown", Message: "shutdown in progress",
		}))
		_, err := s.GetNote(context.Background(), "x")
		if err == nil {
			t.Fatal("expected an error from GetNote on a command failure")
		}
		if errors.Is(err, ErrNoteNotFound) {
			t.Errorf("a database error was reported as ErrNoteNotFound: %v", err)
		}
	})
}
