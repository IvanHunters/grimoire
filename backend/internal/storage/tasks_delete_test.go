package storage

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// A delete that matches no document must surface an error, never a silent
// success. Reported: delete_task / delete_project answered "deleted" while the
// row stayed alive (wrong or empty id), causing duplicates on recreate.
func TestDeleteTask_NoMatchIsError(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("no document deleted returns error", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(0)}))
		if err := s.DeleteTask(context.Background(), "does-not-exist"); err == nil {
			mt.Fatal("expected error when no task was deleted, got nil")
		}
	})

	mt.Run("one document deleted returns nil", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}))
		if err := s.DeleteTask(context.Background(), "exists"); err != nil {
			mt.Fatalf("expected nil error when a task was deleted, got %v", err)
		}
	})
}

func TestDeleteProject_NoMatchIsError(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	mt.Run("no document deleted returns error", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(0)}))
		if err := s.DeleteProject(context.Background(), "does-not-exist"); err == nil {
			mt.Fatal("expected error when no project was deleted, got nil")
		}
	})

	mt.Run("one document deleted returns nil", func(mt *mtest.T) {
		s := &MongoStorage{db: mt.DB}
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}))
		if err := s.DeleteProject(context.Background(), "exists"); err != nil {
			mt.Fatalf("expected nil error when a project was deleted, got %v", err)
		}
	})
}
